package alerting

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// TickInterval is the period of the evaluation loop and the CPA poll.
	TickInterval = 60 * time.Second
	// maxStopPersistReserve caps the part of the StopAndWait deadline kept
	// for the final state write.
	maxStopPersistReserve = time.Second
)

// ErrStopped is returned by StopAndWait when it is called twice.
var ErrStopped = errors.New("alerting service already stopped")

// HandleUsageEvents feeds newly stored usage events, consumed from the CPA of
// cfg, to the down and fallback detectors. It runs on the collector goroutine,
// so it only updates detector state under the detector mutex and never waits
// on I/O. When a fallback episode opened, it wakes Run so the alert does not
// wait for the next tick.
func (s *Service) HandleUsageEvents(_ context.Context, cfg collector.RuntimeConfig, events []usage.Event) {
	if s.observeEventsFrom(cfg.CPAUpstreamURL, events) {
		s.signal(false)
	}
}

// UpdateRuntimeConfig only wakes Run for a fresh poll. The CPA connection
// itself is resolved on every tick through the setup resolver, because this
// call never happens while the collector is disabled.
func (s *Service) UpdateRuntimeConfig(context.Context, collector.RuntimeConfig) {
	s.signal(true)
}

// signal wakes Run without blocking: a wake already queued covers this one.
// poll asks the woken round to poll CPA even if the last poll is recent.
func (s *Service) signal(poll bool) {
	if poll {
		s.pollRequested.Store(true)
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run evaluates once at start, then every TickInterval and on every wake,
// until ctx is done or StopAndWait is called. A wake evaluates the event-fed
// kinds from the cached CPA data when the last poll is under TickInterval
// old, and polls otherwise. The engine, the notifier and persistence are
// driven only from this goroutine (and by StopAndWait's final write).
//
// Ticks run on a context detached from ctx: a process shutdown cancels ctx
// first, and an in-flight send should still finish within the StopAndWait
// deadline instead of being cut at once. Run returns at once when it is
// already running or the service was stopped.
func (s *Service) Run(ctx context.Context) {
	s.runMu.Lock()
	if s.stopped || s.runDone != nil {
		s.runMu.Unlock()
		return
	}
	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	s.runDone, s.cancelWork = done, cancelWork
	s.runMu.Unlock()
	defer close(done)
	defer cancelWork()

	ticker := time.NewTicker(TickInterval)
	defer ticker.Stop()

	s.runTick(ctx, workCtx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.runTick(ctx, workCtx, true)
		case <-s.wake:
			s.runTick(ctx, workCtx, s.pollDue())
		}
	}
}

// runTick runs one round unless Run is stopping, and logs its error.
func (s *Service) runTick(runCtx, workCtx context.Context, poll bool) {
	select {
	case <-runCtx.Done():
		return
	case <-s.stopCh:
		return
	default:
	}
	if poll {
		// A forced poll covers any poll request queued so far.
		s.pollRequested.Store(false)
	}
	if err := s.tick(workCtx, poll); err != nil && workCtx.Err() == nil {
		log.Printf("[alerts] evaluation round failed: %v", err)
	}
	if s.afterTick != nil {
		s.afterTick()
	}
}

// pollDue reports whether a woken round should poll CPA: on request, before
// the first poll, or when the last poll is TickInterval old.
func (s *Service) pollDue() bool {
	if s.pollRequested.Swap(false) {
		return true
	}
	s.stateMu.Lock()
	last := s.lastPollAttempt
	s.stateMu.Unlock()
	return last.IsZero() || s.now().Sub(last) >= TickInterval
}

// StopAndWait stops Run, lets an in-flight round finish until shortly before
// the ctx deadline and then cancels its CPA and Telegram I/O, and persists
// the final engine and detector state; a state read that failed so far is
// tried once more first (loadStateBeforeStop). It returns within the
// deadline: a round still stuck after the cancel is abandoned, and its
// transitions stay pending in the persisted state to be retried after the
// restart. The error is ctx's when the round had to be cut, that of a state
// read that still failed while events were kept since the start (the final
// write is skipped and they are lost), or a persistence failure.
func (s *Service) StopAndWait(ctx context.Context) error {
	s.runMu.Lock()
	if s.stopped {
		s.runMu.Unlock()
		return ErrStopped
	}
	s.stopped = true
	close(s.stopCh)
	done, cancelWork := s.runDone, s.cancelWork
	s.runMu.Unlock()

	var waitErr error
	if done != nil {
		waitCtx, cancelWait := stopWaitContext(ctx)
		select {
		case <-done:
		case <-waitCtx.Done():
			cancelWork()
			waitErr = ctx.Err()
			if waitErr == nil {
				waitErr = context.DeadlineExceeded
			}
			log.Printf("[alerts] the evaluation round did not finish before shutdown; its I/O was cancelled")
		}
		cancelWait()
	}

	loadErr := s.loadStateBeforeStop(ctx)
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.syncDetectorStateLocked()
	persistErr := s.persistLocked(ctx)
	// The final write is the last one: a cancelled round finishing later
	// must not overwrite it.
	s.closed = true
	if waitErr != nil {
		return waitErr
	}
	if loadErr != nil {
		return loadErr
	}
	return persistErr
}

// stopWaitContext returns the context bounding the wait for Run: ctx's
// deadline less a reserve for the final state write.
func stopWaitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	reserve := time.Until(deadline) / 4
	if reserve > maxStopPersistReserve {
		reserve = maxStopPersistReserve
	}
	return context.WithDeadline(ctx, deadline.Add(-reserve))
}
