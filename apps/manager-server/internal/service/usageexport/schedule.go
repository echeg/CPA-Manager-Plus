package usageexport

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// tickInterval is how often the loop reloads the settings and checks whether a
// scheduled run is due. A settings change therefore applies within one tick.
const tickInterval = 30 * time.Second

// Errors of a rejected manual run. The HTTP layer answers 409 for the
// conflicts and 400 for a bad start hour (also ErrFromInFuture and
// ErrFromTooOld from the window planner).
var (
	// ErrRunInProgress rejects a run while another one is in flight.
	ErrRunInProgress = errors.New("an export run is already in progress")
	// ErrNotConfigured rejects a run without a valid receiver URL, service
	// key and source.
	ErrNotConfigured = errors.New("the receiver is not configured")
	// ErrStopping rejects a run once the service is shutting down.
	ErrStopping = errors.New("the usage export is stopping")
	// ErrFromMalformed rejects a start hour that is not an hour-aligned ISO
	// instant.
	ErrFromMalformed = errors.New("the start hour must be an hour-aligned ISO time such as 2026-11-01T00:00:00Z")
)

// Run is the schedule loop. It waits the initial delay, then ticks every 30 s.
// On a tick it reloads the settings and starts a scheduled run when the export
// is enabled and fully configured, no run is in progress and the configured
// interval has passed since the last scheduled run started; the first tick is
// always due. A manual run does not move the schedule. Run returns when ctx is
// done or the service is stopping; an in-flight run is joined by StopAndWait.
func (s *Service) Run(ctx context.Context) {
	var lastScheduled time.Time
	wait := s.initialDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.baseCtx.Done():
			return
		case <-s.after(wait):
		}
		wait = tickInterval
		if started, ok := s.tick(ctx, lastScheduled); ok {
			lastScheduled = started
		}
	}
}

// tick starts a scheduled run when one is due. It reports the start time of
// the run it started.
func (s *Service) tick(ctx context.Context, lastScheduled time.Time) (time.Time, bool) {
	settings, _, err := s.store.LoadUsageExportSettings(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[usage-export] loading the settings failed: %v", err)
		}
		return time.Time{}, false
	}
	if !settings.Enabled || !isConfigured(settings) {
		return time.Time{}, false
	}
	now := s.now()
	interval := time.Duration(effectiveInterval(settings.IntervalMinutes)) * time.Minute
	if !lastScheduled.IsZero() && now.Sub(lastScheduled) < interval {
		return time.Time{}, false
	}
	if err := s.start(settings, TriggerSchedule, nil); err != nil {
		// A run in progress (possibly a manual one) or a stopping service:
		// try again on the next tick.
		return time.Time{}, false
	}
	return now, true
}

// Trigger starts a manual run in the background and returns at once. from is
// an optional start hour (empty means the receiver's cursor decides). A manual
// run is allowed while the export is disabled, but needs a configured
// receiver. It is rejected while another run is in progress or the service is
// stopping. ctx only bounds reading the settings; the run itself uses the
// service's base context.
func (s *Service) Trigger(ctx context.Context, from string) error {
	var fromHour *time.Time
	if raw := strings.TrimSpace(from); raw != "" {
		hour, ok := parseHourBucket(raw)
		if !ok {
			return ErrFromMalformed
		}
		if _, err := planBuckets(s.now(), nil, &hour); err != nil {
			return err
		}
		fromHour = &hour
	}
	if s.isStopping() {
		return ErrStopping
	}
	settings, _, err := s.store.LoadUsageExportSettings(ctx)
	if err != nil {
		return fmt.Errorf("loading the usage export settings: %w", err)
	}
	if !isConfigured(settings) {
		return ErrNotConfigured
	}
	return s.start(settings, TriggerManual, fromHour)
}

// start claims the overlap guard and runs one export in the background on the
// base context. It fails when a run is in progress or the service is stopping.
func (s *Service) start(settings appmodel.UsageExportSettings, trigger string, from *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return ErrStopping
	}
	if s.running {
		return ErrRunInProgress
	}
	s.running = true
	s.runs.Add(1)
	go func() {
		defer s.runs.Done()
		defer s.setRunning(false)
		// runOnce logs and records its own outcome.
		_ = s.runOnce(s.baseCtx, settings, trigger, from)
	}()
	return nil
}

// StopAndWait refuses new runs, cancels the base context and waits for an
// in-flight run to record its outcome, until ctx ends. It is safe to call more
// than once.
func (s *Service) StopAndWait(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.cancelBase()

	done := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Settings returns the public view of the stored settings; defaults when none
// were saved yet.
func (s *Service) Settings(ctx context.Context) (SettingsView, error) {
	settings, _, err := s.store.LoadUsageExportSettings(ctx)
	if err != nil {
		return SettingsView{}, fmt.Errorf("loading the usage export settings: %w", err)
	}
	return viewSettings(settings), nil
}

// SaveSettings merges a settings change into the stored settings, validates
// and saves the result. A rejected change is a *SettingsError; a change based
// on an older revision than the stored one is ErrSettingsChanged. The
// scheduler picks the change up at its next tick.
func (s *Service) SaveSettings(ctx context.Context, in SettingsInput) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	stored, _, err := s.store.LoadUsageExportSettings(ctx)
	if err != nil {
		return fmt.Errorf("loading the usage export settings: %w", err)
	}
	// The change carries every field, so one made over settings that were
	// changed meanwhile would silently write the old values back.
	if in.Revision != nil && *in.Revision != stored.Revision {
		return ErrSettingsChanged
	}
	merged, err := mergeSettings(stored, in)
	if err != nil {
		return err
	}
	merged.Revision = stored.Revision + 1
	if err := s.store.SaveUsageExportSettings(ctx, merged); err != nil {
		return fmt.Errorf("saving the usage export settings: %w", err)
	}
	return nil
}

// Status returns the stored status of the last run plus whether a run is in
// progress now.
func (s *Service) Status(ctx context.Context) (Status, error) {
	// Read running first: a run that finishes in between has already written
	// its status, so the answer is never "idle" with the previous run's state.
	running := s.isRunning()
	state, err := loadState(ctx, s.store)
	if err != nil {
		return Status{}, fmt.Errorf("loading the usage export status: %w", err)
	}
	// The admin key fingerprints are never shown.
	state.AdminKeyFingerprints = nil
	// The pending backfill as of now, so the page never offers a start hour
	// the receiver has meanwhile aged out.
	// A gap that is lost entirely is not offered at all.
	now := s.now()
	gap, _ := pendingBackfill(state, now)
	state.setBackfill(gap)
	// Nor a warning's hour that aged out since the run.
	state.LastRun.dropAgedStarts(now)
	// An alias result of a receiver or source no longer configured says
	// nothing about the current one.
	if state.AliasSync != nil {
		current, _, err := s.store.LoadUsageExportSettings(ctx)
		if err != nil || !sameReceiver(current, state.AliasSync.receiverSettings()) {
			state.AliasSync = nil
		}
	}
	return Status{Running: running, storedState: state}, nil
}

func (s *Service) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *Service) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping
}

func (s *Service) setRunning(running bool) {
	s.mu.Lock()
	s.running = running
	s.mu.Unlock()
}

// isConfigured reports whether the settings carry a valid receiver URL, a
// service key and a valid source, i.e. whether a run could reach the receiver.
func isConfigured(settings appmodel.UsageExportSettings) bool {
	_, err := newReceiverClient(settings.ReceiverBaseURL, settings.ServiceKey, settings.Source, nil)
	return err == nil
}
