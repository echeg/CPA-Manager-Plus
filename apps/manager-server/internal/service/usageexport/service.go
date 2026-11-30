package usageexport

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

const (
	// defaultInitialDelay keeps the first scheduled run out of the startup
	// burst.
	defaultInitialDelay = time.Minute
	// statusWriteTimeout bounds the status write after a run. The write uses a
	// context detached from the run's, so a cancelled run still records why.
	statusWriteTimeout = 5 * time.Second
	// hourMS is one bucket in milliseconds.
	hourMS = int64(time.Hour / time.Millisecond)
)

// analyticsSource reads usage analytics; monitoring.Service implements it.
type analyticsSource interface {
	Analytics(ctx context.Context, req monitoring.Request) (monitoring.Response, error)
}

// Service exports hourly per-key usage to the configured receiver. It owns the
// settings, the run status and the run loop. Every time source, wait and the
// HTTP client are fields so tests drive them without real timers or network.
type Service struct {
	store     settingsStore
	analytics analyticsSource

	// httpClient is copied by every receiver client; redirects are always
	// refused regardless of its CheckRedirect.
	httpClient *http.Client
	// now is the clock. The read time of an hour is taken from it just
	// before that hour's analytics call.
	now func() time.Time
	// sleep waits between receiver retries and returns early with ctx.Err().
	sleep func(ctx context.Context, d time.Duration) error
	// after is the tick source of the schedule loop.
	after func(d time.Duration) <-chan time.Time
	// initialDelay is waited before the first scheduled tick.
	initialDelay time.Duration

	// baseCtx is the context of every run, scheduled or manual, so a run
	// never depends on Run having started. StopAndWait cancels it.
	baseCtx    context.Context
	cancelBase context.CancelFunc
	// runs tracks in-flight runs so StopAndWait can join them.
	runs sync.WaitGroup
	// settingsMu serializes the load-merge-save of a settings change.
	settingsMu sync.Mutex

	// mu guards running and stopping. running is the one overlap guard of
	// scheduled and manual runs; stopping refuses new runs for good.
	mu       sync.Mutex
	running  bool
	stopping bool
}

// New builds the service over the settings repository and the monitoring
// service. The export stays disabled until settings enable it.
func New(store settingsStore, analytics analyticsSource) *Service {
	baseCtx, cancel := context.WithCancel(context.Background())
	return &Service{
		baseCtx:      baseCtx,
		cancelBase:   cancel,
		store:        store,
		analytics:    analytics,
		httpClient:   &http.Client{},
		now:          time.Now,
		sleep:        sleepContext,
		after:        time.After,
		initialDelay: defaultInitialDelay,
	}
}

// runOnce performs one export run with the given settings and records its
// outcome in the stored status, once, after the run. It returns the run's own
// error; when the run succeeded but the status could not be written, it
// returns that write error instead. from overrides the window start.
func (s *Service) runOnce(ctx context.Context, settings appmodel.UsageExportSettings, trigger string, from *time.Time) error {
	summary, runErr := s.export(ctx, settings, trigger, from)

	outcome := "ok"
	errText := ""
	if runErr != nil {
		errText = sanitizeError(runErr.Error(), settings.ServiceKey)
		outcome = "failed: " + errText
	}
	log.Printf("[usage-export] %s run: hours=%d rows_sent=%d rows_changed=%d skipped_keys=%d invalid_rows=%d first_invalid=%s incomplete_hours=%d first_incomplete=%s first_skipped=%s outcome=%s",
		trigger, summary.Hours, summary.RowsSent, summary.RowsChanged, summary.SkippedKeys,
		summary.InvalidRows, bucketOrNone(summary.FirstInvalidBucket), summary.IncompleteHours,
		bucketOrNone(summary.FirstIncompleteBucket), bucketOrNone(summary.FirstSkippedBucket), outcome)
	if summary.FirstSkippedBucket != nil {
		log.Printf("[usage-export] the catch-up was capped at 14 days: hours from %s were not sent; backfill them with a manual run from that hour",
			*summary.FirstSkippedBucket)
	}

	saveErr := s.recordRun(ctx, summary, runErr != nil, errText, from)
	if saveErr != nil {
		log.Printf("[usage-export] saving the run status failed: %s", sanitizeError(saveErr.Error(), settings.ServiceKey))
	}
	if runErr != nil {
		return runErr
	}
	return saveErr
}

// export reads the receiver's cursor, reads every hour of the window, then
// uploads the hours oldest first. Nothing is uploaded unless every hour was
// read. The summary reflects how far the run got.
func (s *Service) export(ctx context.Context, settings appmodel.UsageExportSettings, trigger string, from *time.Time) (RunSummary, error) {
	summary := RunSummary{Trigger: trigger}

	client, err := newReceiverClient(settings.ReceiverBaseURL, settings.ServiceKey, settings.Source, s.httpClient)
	if err != nil {
		return summary, fmt.Errorf("the receiver is not configured: %w", err)
	}
	client.sleep = s.sleep
	client.now = s.now

	state, err := client.fetchState(ctx)
	if err != nil {
		return summary, err
	}
	plan, err := planBuckets(s.now(), state.LatestBucket, from)
	if err != nil {
		return summary, fmt.Errorf("planning the hours to send: %w", err)
	}
	summary.Hours = len(plan.buckets)
	if plan.firstSkipped != nil {
		summary.FirstSkippedBucket = bucketRef(*plan.firstSkipped)
	}

	buckets := make([]uploadBucket, 0, len(plan.buckets))
	for _, hour := range plan.buckets {
		if err := ctx.Err(); err != nil {
			return summary, fmt.Errorf("the run was cancelled: %w", err)
		}
		label := formatBucket(hour)
		readAt := s.now()
		fromMS := hour.UnixMilli()
		resp, err := s.analytics.Analytics(ctx, monitoring.Request{
			FromMS:  fromMS,
			ToMS:    fromMS + hourMS,
			Include: monitoring.Include{APIKeyStats: true},
		})
		if err != nil {
			return summary, fmt.Errorf("reading usage for %s: %w", label, err)
		}
		var limitations []string
		if resp.Coverage != nil {
			limitations = resp.Coverage.FidelityLimitations
		}
		bucket := toUploadBucket(label, resp.APIKeyStats, limitations)
		bucket.ReadAt = readAt
		bucket.GeneratedAt = formatGeneratedAt(readAt)
		summary.addBucket(bucket)
		buckets = append(buckets, bucket)
	}

	for _, request := range chunkUploads(buckets) {
		request.Source = settings.Source
		request.GeneratedAt = requestGeneratedAt(request, s.now())
		result, err := client.upload(ctx, request)
		if err != nil {
			return summary, err
		}
		summary.RowsSent += request.RowCount
		summary.RowsChanged += result.RowsChanged
	}
	return summary, nil
}

// addBucket folds one mapped hour's warnings into the summary.
func (r *RunSummary) addBucket(bucket uploadBucket) {
	r.SkippedKeys += bucket.SkippedKeys
	if bucket.InvalidRows > 0 {
		r.InvalidRows += bucket.InvalidRows
		if r.FirstInvalidBucket == nil {
			r.FirstInvalidBucket = stringRef(bucket.Bucket)
		}
	}
	if bucket.Incomplete {
		r.IncompleteHours++
		if r.FirstIncompleteBucket == nil {
			r.FirstIncompleteBucket = stringRef(bucket.Bucket)
		}
	}
}

// recordRun writes the status of a finished run. It runs on a context that
// survives the run's cancellation, bounded by statusWriteTimeout. errText is
// already sanitized. The previous last_success_at is kept by a failed run.
// from is the run's manual start hour, which may clear backfill_from.
func (s *Service) recordRun(ctx context.Context, summary RunSummary, failed bool, errText string, from *time.Time) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusWriteTimeout)
	defer cancel()

	state, err := loadState(writeCtx, s.store)
	if err != nil {
		// A failed read must not block recording this run; only the previous
		// last_success_at is lost.
		log.Printf("[usage-export] reading the previous run status failed; overwriting it: %v", err)
		state = storedState{}
	}
	finishedAt := s.now().UTC()
	state.LastFinishedAt = &finishedAt
	state.LastRun = &summary
	state.BackfillFrom = nextBackfillFrom(state.BackfillFrom, summary, failed, from)
	if failed {
		state.LastError = errText
	} else {
		state.LastSuccessAt = &finishedAt
		state.LastError = ""
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encoding the run status: %w", err)
	}
	if err := s.store.SaveUsageExportState(writeCtx, data); err != nil {
		return fmt.Errorf("saving the run status: %w", err)
	}
	return nil
}

func bucketRef(t time.Time) *string { return stringRef(formatBucket(t)) }

// bucketOrNone renders an optional hour for the run log line.
func bucketOrNone(bucket *string) string {
	if bucket == nil {
		return "none"
	}
	return *bucket
}

func stringRef(s string) *string { return &s }
