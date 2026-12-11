package usageexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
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

	// aliases and clientKeys feed the alias sync that follows every run's
	// usage uploads; both nil (the default) means no alias sync runs. Set
	// them with WithAliasSync before the service starts.
	aliases    aliasSource
	clientKeys func(context.Context) (CPAKeys, error)
	// adminKey is the plaintext admin key of the configuration
	// (CPA_MANAGER_ADMIN_KEY or its file), or empty. The alias sync filters
	// an alias that contains it, and also checks every alias against the
	// stored credential. Set it with WithAdminKey.
	adminKey string
	// protector seals the admin key fingerprints of the Management Key and
	// the service key with the data key (newFingerprints); nil stores none of
	// them. Set it with WithProtector.
	protector *security.Protector
	// pendingAdminKeys are admin key fingerprints the alias sync found but
	// could not store yet (rememberAdminKeys) or found before the run was
	// cancelled; recordRun stores them too.
	// Only the run in progress uses them, and runs never overlap.
	pendingAdminKeys []string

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

// WithAliasSync enables the alias sync after every run's usage uploads:
// aliases reads the local alias table and clientKeys the configured raw client
// keys and the Management Key the credential filter needs
// (ClientKeysFromSetup). Without both, no alias sync runs. It must be called
// before the service starts.
func (s *Service) WithAliasSync(aliases aliasSource, clientKeys func(context.Context) (CPAKeys, error)) *Service {
	s.aliases = aliases
	s.clientKeys = clientKeys
	return s
}

// WithAdminKey gives the alias sync the plaintext admin key of the
// configuration, a secret like the Management Key: an alias that contains it
// is filtered and its hash is never sent. An empty key changes nothing. It
// must be called before the service starts.
func (s *Service) WithAdminKey(adminKey string) *Service {
	s.adminKey = adminKey
	return s
}

// WithProtector gives the alias sync the data key protector that the
// Management Key and the service key are stored with. The alias sync seals
// the admin key fingerprint of either key with it, so that fingerprint
// survives an admin key reset without letting a copy of the database test
// guesses of the key. Without a protector no fingerprint of either key is
// stored. It must be called before the service starts.
func (s *Service) WithProtector(protector *security.Protector) *Service {
	s.protector = protector
	return s
}

// runOnce performs one export run with the given settings, then the alias
// sync, and records both outcomes in the stored status, once, after the run.
// It returns the usage run's own error (the alias sync never changes it);
// when the run succeeded but the status could not be written, it returns
// that write error instead. from overrides the window start.
func (s *Service) runOnce(ctx context.Context, settings appmodel.UsageExportSettings, trigger string, from *time.Time) error {
	summary, gap, runErr := s.export(ctx, settings, trigger, from)
	// Last success is when the usage uploads finished: the alias sync's
	// retries only move the finish time.
	usageFinishedAt := s.now().UTC()

	outcome := "ok"
	errText := ""
	if runErr != nil {
		errText = sanitizeError(runErr.Error(), settings.ServiceKey)
		outcome = "failed: " + errText
	}
	log.Printf("[usage-export] %s run: hours=%d rows_sent=%d rows_changed=%d skipped_keys=%d invalid_rows=%d first_invalid=%s incomplete_hours=%d first_incomplete=%s first_skipped=%s expired_hours=%d outcome=%s",
		trigger, summary.Hours, summary.RowsSent, summary.RowsChanged, summary.SkippedKeys,
		summary.InvalidRows, bucketOrNone(summary.FirstInvalidBucket), summary.IncompleteHours,
		bucketOrNone(summary.FirstIncompleteBucket), bucketOrNone(summary.FirstSkippedBucket),
		summary.ExpiredHours, outcome)
	if gap != nil {
		// The instruction names the oldest hour of the gap the receiver still
		// accepts now: a manual run from an older one is refused.
		if pending, _ := clampGap(*gap, s.now()); pending != nil {
			lost := ""
			if pending.expired {
				lost = " (the hours before it are older than the receiver accepts and can no longer be sent)"
			}
			log.Printf("[usage-export] the catch-up was capped at 14 days: hours from %s were not sent%s; backfill them with a manual run from that hour",
				formatBucket(pending.from), lost)
		}
	}

	// The alias sync runs whatever the outcome of the usage uploads: alias
	// freshness does not depend on usage hours. A URL that did not answer the
	// state request as the receiver is sent nothing, aliases included.
	var alias *AliasSyncStatus
	if ctx.Err() == nil && errors.As(runErr, new(receiverUnverifiedError)) {
		log.Printf("[usage-export] alias sync: not run, the receiver did not answer the state request; the previous alias sync status stays")
	} else {
		alias = s.syncAliases(ctx, settings)
	}

	saveErr := s.recordRun(ctx, settings, summary, gap, runErr != nil, errText, from, usageFinishedAt, alias)
	if saveErr != nil {
		log.Printf("[usage-export] recording the run status failed: %s", sanitizeError(saveErr.Error(), settings.ServiceKey))
	}
	if runErr != nil {
		return runErr
	}
	return saveErr
}

// receiverUnverifiedError wraps the error of a run whose state request
// failed, or whose cursor a run without a start hour refused as not an hour.
// That request is the only check that the configured URL is the receiver: it
// must answer for the run's source with a latestBucket. Its text and error
// chain are the wrapped error's.
type receiverUnverifiedError struct{ error }

func (e receiverUnverifiedError) Unwrap() error { return e.error }

// export reads the receiver's cursor, reads every hour of the window, then
// uploads the hours oldest first. Nothing is uploaded unless every hour was
// read. The summary reflects how far the run got; gap is the range a capped
// catch-up left unsent, or nil.
func (s *Service) export(ctx context.Context, settings appmodel.UsageExportSettings, trigger string, from *time.Time) (summary RunSummary, gap *backfillGap, err error) {
	summary = RunSummary{Trigger: trigger}

	client, err := newReceiverClient(settings.ReceiverBaseURL, settings.ServiceKey, settings.Source, s.httpClient)
	if err != nil {
		return summary, nil, fmt.Errorf("the receiver is not configured: %w", err)
	}
	client.sleep = s.sleep
	client.now = s.now

	state, err := client.fetchState(ctx)
	if err != nil {
		return summary, nil, receiverUnverifiedError{err}
	}
	now := s.now()
	if from != nil {
		// The start hour was checked when the run was accepted. Reading the
		// cursor can outlast the hour, after which that hour is refused; the
		// run then starts at the oldest hour still accepted, as it would have
		// dropped the aged hour while reading.
		if earliest := earliestAcceptedHour(now); from.Before(earliest) {
			log.Printf("[usage-export] the manual start hour %s became older than the receiver accepts (400 days) before the run read it; starting at %s",
				formatBucket(*from), formatBucket(earliest))
			from = &earliest
		}
	}
	plan, err := planBuckets(now, state.LatestBucket, from)
	if err != nil {
		err = fmt.Errorf("planning the hours to send: %w", err)
		if errors.Is(err, ErrMalformedLatestBucket) {
			// A run without a start hour, scheduled or manual, refuses a
			// cursor that is not an hour, so the state answer did not verify
			// the receiver: it is sent nothing, aliases included. A manual
			// run with a start hour accepts it.
			err = receiverUnverifiedError{err}
		}
		return summary, nil, err
	}
	if plan.firstSkipped != nil {
		// The gap ends where the capped window starts. A cursor more than 400
		// days old puts its start at hours the receiver refuses, which no run
		// can send: it starts at the oldest hour still accepted.
		until := plan.buckets[0]
		if gap, _ = clampGap(backfillGap{from: *plan.firstSkipped, until: &until}, now); gap != nil {
			summary.FirstSkippedBucket = bucketRef(gap.from)
		}
	}

	buckets := make([]uploadBucket, 0, len(plan.buckets))
	// expired marks the hours read that became older than the receiver
	// accepts before they were sent, or completely sent; nil until the
	// reading is done.
	var expired []bool
	// next is the oldest hour that no sent request has completed yet.
	next := 0
	// However the run ends, its warnings are those of every hour it read, so
	// a failed read or upload keeps the warnings of the hours before it.
	defer func() {
		earliest := earliestAcceptedHour(s.now())
		if expired == nil {
			expired = make([]bool, len(buckets))
		}
		if err != nil {
			// The run failed or was cancelled before it completed the hours
			// from next on: those read that have aged since can no longer be
			// sent, by any run.
			for k := next; k < len(buckets) && plan.buckets[k].Before(earliest); k++ {
				summary.markExpired(expired, buckets, k)
			}
		}
		summary.setWarnings(buckets, expired, earliest)
		if summary.ExpiredHours > 0 {
			log.Printf("[usage-export] %d hours with usage became older than the receiver accepts (400 days) while the run was reading or sending them and were not sent",
				summary.ExpiredHours)
		}
	}()
	for _, hour := range plan.buckets {
		if err := ctx.Err(); err != nil {
			return summary, gap, fmt.Errorf("the run was cancelled: %w", err)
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
			return summary, gap, fmt.Errorf("reading usage for %s: %w", label, err)
		}
		summary.Hours++
		var limitations []string
		if resp.Coverage != nil {
			limitations = resp.Coverage.FidelityLimitations
		}
		bucket := toUploadBucket(label, resp.APIKeyStats, limitations)
		bucket.ReadAt = readAt
		bucket.GeneratedAt = formatGeneratedAt(readAt)
		buckets = append(buckets, bucket)
	}

	// Reading a long backfill can outlast the hour, and its oldest hours then
	// age past what the receiver accepts: they would fail the first upload
	// and every retry of it. They are not sent, and the ones with usage of a
	// client key, sendable or dropped as invalid, count as expired.
	expired = make([]bool, len(buckets))
	earliest := earliestAcceptedHour(s.now())
	aged := 0
	for aged < len(buckets) && plan.buckets[aged].Before(earliest) {
		summary.markExpired(expired, buckets, aged)
		aged++
	}
	next = aged

	// The first checkpoint of a capped run moves the receiver's cursor past
	// the gap, after which nothing can name the gap again: record it first.
	if gap != nil {
		if err := s.recordPendingBackfill(ctx, gap); err != nil {
			return summary, gap, fmt.Errorf("recording the hours the catch-up leaves unsent: %w", err)
		}
	}
	if plan.keepCursor {
		log.Printf("[usage-export] the manual run starts at %s, after the first hour scheduled runs still send again; it sends no checkpoint, so the receiver's position stays and later runs still send the hours before it",
			formatBucket(plan.buckets[0]))
	}

	// position maps an hour to its index among the hours read.
	position := make(map[string]int, len(buckets))
	for k, bucket := range buckets {
		position[bucket.Bucket] = k
	}
	// Requests are built one at a time as they are sent, so a long backfill
	// is held in memory once, as mapped hours, and not again as requests.
	err = chunkUploads(buckets[aged:], func(chunk uploadRequest) error {
		// The request carries the hours from next through its newest entry
		// or its checkpoint: rows of each, or only their completion.
		last := next
		if n := len(chunk.Buckets); n > 0 {
			last = max(last, position[chunk.Buckets[n-1].Bucket])
		}
		if chunk.Checkpoint != "" {
			last = max(last, position[chunk.Checkpoint])
		}
		var sent uploadRequest
		var threshold time.Time
		result, err := client.upload(ctx, func() (uploadRequest, bool) {
			// Sending, and a retry's wait, can outlast the hour too: the
			// hours that aged out since are dropped before every attempt.
			threshold = earliestAcceptedHour(s.now())
			sent = dropExpired(chunk, threshold)
			if plan.keepCursor {
				sent.Checkpoint = ""
			}
			sent.Source = settings.Source
			sent.GeneratedAt = requestGeneratedAt(sent, s.now())
			return sent, sent.RowCount > 0 || sent.Checkpoint != ""
		})
		// The request's hours that had aged when its last attempt was
		// prepared were not sent, or not completely, like the ones that aged
		// while reading. An hour split across requests counts once.
		for k := next; k <= last; k++ {
			if plan.buckets[k].Before(threshold) {
				summary.markExpired(expired, buckets, k)
			}
		}
		if err != nil {
			return err
		}
		summary.RowsSent += sent.RowCount
		summary.RowsChanged += result.RowsChanged
		if chunk.Checkpoint != "" {
			next = position[chunk.Checkpoint] + 1
		}
		return nil
	})
	return summary, gap, err
}

// markExpired counts the hour at k as expired when it held usage of a client
// key and was not counted yet. Its warnings then leave the summary: they could
// only offer a start hour the receiver refuses.
func (r *RunSummary) markExpired(expired []bool, buckets []uploadBucket, k int) {
	if expired[k] || !buckets[k].hasKeyUsage() {
		return
	}
	expired[k] = true
	r.ExpiredHours++
}

// hasKeyUsage reports whether the hour held usage of a client key: rows to
// send or rows dropped as invalid.
func (b uploadBucket) hasKeyUsage() bool {
	return len(b.Keys) > 0 || b.InvalidRows > 0
}

// dropExpired removes the entries of hours older than earliest from request,
// and a checkpoint naming such an hour: the receiver would refuse the whole
// request for them.
func dropExpired(request uploadRequest, earliest time.Time) uploadRequest {
	isExpired := func(bucket string) bool {
		hour, ok := parseHourBucket(bucket)
		return ok && hour.Before(earliest)
	}
	kept := make([]uploadBucket, 0, len(request.Buckets))
	for _, entry := range request.Buckets {
		if !isExpired(entry.Bucket) {
			kept = append(kept, entry)
			continue
		}
		for _, key := range entry.Keys {
			request.RowCount -= len(key.Models)
		}
	}
	request.Buckets = kept
	if request.Checkpoint != "" && isExpired(request.Checkpoint) {
		request.Checkpoint = ""
	}
	return request
}

// recordPendingBackfill adds a capped run's gap to the stored pending
// backfill before the run uploads anything.
func (s *Service) recordPendingBackfill(ctx context.Context, gap *backfillGap) error {
	state, err := loadState(ctx, s.store)
	if err != nil {
		return err
	}
	state.applyBackfill(gap, nil, s.now())
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.store.SaveUsageExportState(ctx, data)
}

// setWarnings sets the summary's warnings from the hours read. An hour marked
// in expired is left out: expired_hours reports it. A warning names its oldest
// hour that is not older than earliest, so it never offers a start hour the
// receiver refuses; the counts keep the older hours.
func (r *RunSummary) setWarnings(buckets []uploadBucket, expired []bool, earliest time.Time) {
	r.SkippedKeys, r.InvalidRows, r.IncompleteHours = 0, 0, 0
	r.FirstInvalidBucket, r.FirstIncompleteBucket = nil, nil
	for k, bucket := range buckets {
		if k < len(expired) && expired[k] {
			continue
		}
		hour, ok := parseHourBucket(bucket.Bucket)
		r.addBucket(bucket, ok && !hour.Before(earliest))
	}
}

// addBucket folds one mapped hour's warnings into the summary; named reports
// whether the hour may be named as a warning's first hour.
func (r *RunSummary) addBucket(bucket uploadBucket, named bool) {
	r.SkippedKeys += bucket.SkippedKeys
	if bucket.InvalidRows > 0 {
		r.InvalidRows += bucket.InvalidRows
		if r.FirstInvalidBucket == nil && named {
			r.FirstInvalidBucket = stringRef(bucket.Bucket)
		}
	}
	if bucket.Incomplete {
		r.IncompleteHours++
		if r.FirstIncompleteBucket == nil && named {
			r.FirstIncompleteBucket = stringRef(bucket.Bucket)
		}
	}
}

// recordRun writes the status of a finished run. It runs on a context that
// survives the run's cancellation, bounded by statusWriteTimeout. errText is
// already sanitized. The previous last_success_at is kept by a failed run.
// gap is a capped run's unsent range; from is the run's manual start hour,
// which may clear the pending backfill. settings are the ones the run used.
// usageFinishedAt, when the usage uploads ended, becomes the last success
// time of a successful run and is the time the backfill is settled at, so an
// hour that ages out during the alias sync's retries still counts as sent;
// the finish time is the time of recording.
// alias is the run's alias sync result: nil keeps the stored one, and so does
// a result for a receiver or source the settings no longer name. It never
// touches the usage fields.
func (s *Service) recordRun(ctx context.Context, settings appmodel.UsageExportSettings, summary RunSummary, gap *backfillGap, failed bool, errText string, from *time.Time, usageFinishedAt time.Time, alias *AliasSyncStatus) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusWriteTimeout)
	defer cancel()

	// A settings save waits until the status is written, so the receiver
	// cannot change between the check below and the write.
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	state, err := loadState(writeCtx, s.store)
	if err != nil {
		// The previous status holds backfill_from, the only record of hours
		// a capped catch-up left unsent. Writing over it blind could lose
		// that gap, so this run's outcome stays in the log only.
		return fmt.Errorf("reading the previous run status, so this run's status was not saved: %w", err)
	}
	finishedAt := s.now().UTC()
	state.LastFinishedAt = &finishedAt
	state.LastRun = &summary
	// The alias result was sent with the same settings, so one check covers
	// both it and a manual run's sent gap.
	sentGap := !failed && from != nil
	stillConfigured := (sentGap || alias != nil) && s.receiverStillConfigured(writeCtx, settings)
	var sentFrom *time.Time
	if sentGap && stillConfigured {
		sentFrom = from
	}
	// A later read clamps the stored gap again, so settling it at the end of
	// the uploads never offers an hour the receiver refuses.
	state.applyBackfill(gap, sentFrom, usageFinishedAt)
	if alias != nil && stillConfigured {
		state.AliasSync = alias
	}
	// The alias sync's own write of an admin key fingerprint failed: this
	// write stores it instead.
	state.AdminKeyFingerprints = mergeFingerprints(state.AdminKeyFingerprints, s.pendingAdminKeys)
	if failed {
		state.LastError = errText
	} else {
		succeededAt := usageFinishedAt.UTC()
		state.LastSuccessAt = &succeededAt
		state.LastError = ""
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encoding the run status: %w", err)
	}
	if err := s.store.SaveUsageExportState(writeCtx, data); err != nil {
		return fmt.Errorf("saving the run status: %w", err)
	}
	s.pendingAdminKeys = nil
	return nil
}

// receiverStillConfigured reports whether the stored settings still name the
// receiver and source a run used. What the run sent to a receiver that was
// replaced while it ran says nothing about the replacement: a manual run's
// gap stays pending and the alias result is not recorded. A failed read
// counts as changed.
func (s *Service) receiverStillConfigured(ctx context.Context, used appmodel.UsageExportSettings) bool {
	current, _, err := s.store.LoadUsageExportSettings(ctx)
	if err != nil {
		log.Printf("[usage-export] reading the settings to confirm the receiver failed; the pending backfill and the previous alias sync status stay: %v", err)
		return false
	}
	if sameReceiver(current, used) {
		return true
	}
	log.Printf("[usage-export] the receiver or source changed while the run was sending; the pending backfill stays for the new receiver and the alias sync result is not recorded")
	return false
}

// sameReceiver reports whether two settings send to the same receiver base URL
// under the same source, i.e. to the same cursor.
func sameReceiver(a, b appmodel.UsageExportSettings) bool {
	urlA, errA := normalizeReceiverBaseURL(a.ReceiverBaseURL)
	urlB, errB := normalizeReceiverBaseURL(b.ReceiverBaseURL)
	return errA == nil && errB == nil && urlA == urlB && a.Source == b.Source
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
