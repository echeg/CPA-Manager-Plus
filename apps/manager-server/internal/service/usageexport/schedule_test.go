package usageexport

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

// memStore is a goroutine-safe settingsStore held in memory. Like the SQLite
// repository, its state methods fail on a done context.
type memStore struct {
	mu       sync.Mutex
	settings appmodel.UsageExportSettings
	saved    bool
	state    []byte
}

func newMemStore(settings appmodel.UsageExportSettings) *memStore {
	return &memStore{settings: settings, saved: true}
}

func (m *memStore) LoadUsageExportSettings(context.Context) (appmodel.UsageExportSettings, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings, m.saved, nil
}

func (m *memStore) SaveUsageExportSettings(_ context.Context, settings appmodel.UsageExportSettings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings, m.saved = settings, true
	return nil
}

func (m *memStore) LoadUsageExportState(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.state...), nil
}

func (m *memStore) SaveUsageExportState(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = append([]byte(nil), data...)
	return nil
}

func (m *memStore) update(change func(*appmodel.UsageExportSettings)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(&m.settings)
}

// fakeAfter is the loop's tick source. Every request is recorded and announced
// on requested; the loop wakes when the test sends on ticks. Nothing waits on
// a real timer.
type fakeAfter struct {
	mu        sync.Mutex
	durations []time.Duration
	requested chan time.Duration
	ticks     chan time.Time
}

func newFakeAfter() *fakeAfter {
	return &fakeAfter{requested: make(chan time.Duration, 64), ticks: make(chan time.Time)}
}

func (f *fakeAfter) after(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	f.durations = append(f.durations, d)
	f.mu.Unlock()
	f.requested <- d
	return f.ticks
}

func (f *fakeAfter) got() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.durations...)
}

// expectWait reads the loop's next wait request; once it arrives the previous
// tick has been handled completely.
func (f *fakeAfter) expectWait(t *testing.T, want time.Duration) {
	t.Helper()
	if got := <-f.requested; got != want {
		t.Fatalf("the loop waited %s, want %s", got, want)
	}
}

// tick fires the pending wait and waits until the loop handled the tick.
func (f *fakeAfter) tick(t *testing.T) {
	t.Helper()
	f.ticks <- time.Time{}
	f.expectWait(t, tickInterval)
}

// gatedAnalytics blocks every call until release is closed. entered is
// signalled by the first call. With honourCtx a cancelled run context ends
// the wait.
type gatedAnalytics struct {
	entered   chan struct{}
	release   chan struct{}
	honourCtx bool
	calls     atomic.Int32
}

func newGatedAnalytics(honourCtx bool) *gatedAnalytics {
	return &gatedAnalytics{entered: make(chan struct{}, 1), release: make(chan struct{}), honourCtx: honourCtx}
}

func (g *gatedAnalytics) Analytics(ctx context.Context, _ monitoring.Request) (monitoring.Response, error) {
	g.calls.Add(1)
	select {
	case g.entered <- struct{}{}:
	default:
	}
	if g.honourCtx {
		select {
		case <-g.release:
		case <-ctx.Done():
			return monitoring.Response{}, ctx.Err()
		}
	} else {
		<-g.release
	}
	return monitoring.Response{}, nil
}

func (r *fakeReceiver) stateRequests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.stateReqs)
}

// scheduleFixture is a service on an in-memory store, the fake receiver, the
// fake clock and the fake tick source.
type scheduleFixture struct {
	svc   *Service
	st    *memStore
	rcv   *fakeReceiver
	clock *fakeClock
	ticks *fakeAfter
}

func newScheduleFixture(t *testing.T, analytics analyticsSource, change func(*appmodel.UsageExportSettings)) *scheduleFixture {
	t.Helper()
	rcv := newFakeReceiver(t)
	settings := rcv.settings()
	if change != nil {
		change(&settings)
	}
	f := &scheduleFixture{st: newMemStore(settings), rcv: rcv, clock: newFakeClock(runNow), ticks: newFakeAfter()}
	if analytics == nil {
		analytics = analyticsFunc(func(context.Context, monitoring.Request) (monitoring.Response, error) {
			return monitoring.Response{}, nil
		})
	}
	f.svc = newTestService(f.st, analytics, rcv, f.clock)
	f.svc.after = f.ticks.after
	t.Cleanup(func() { _ = f.svc.StopAndWait(context.Background()) })
	return f
}

// startLoop runs the loop until the test ends and waits for its initial delay
// request. The returned channel closes when Run returns.
func (f *scheduleFixture) startLoop(t *testing.T, ctx context.Context) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.svc.Run(ctx)
	}()
	f.ticks.expectWait(t, f.svc.initialDelay)
	return done
}

// waitRuns joins every run started so far. Call it only while the loop is
// parked in a wait, so no run starts concurrently.
func (f *scheduleFixture) waitRuns() { f.svc.runs.Wait() }

func (f *scheduleFixture) status(t *testing.T) Status {
	t.Helper()
	status, err := f.svc.Status(context.Background())
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return status
}

func disable(s *appmodel.UsageExportSettings) { s.Enabled = false }

func TestRunDisabledExportNeverCallsTheReceiver(t *testing.T) {
	f := newScheduleFixture(t, nil, disable)
	ctx, cancel := context.WithCancel(context.Background())
	done := f.startLoop(t, ctx)

	for range 3 {
		f.ticks.tick(t)
	}
	f.waitRuns()
	cancel()
	<-done

	if n := f.rcv.stateRequests(); n != 0 || len(f.rcv.gotUploads()) != 0 {
		t.Fatalf("a disabled export reached the receiver: %d cursor reads, %d uploads", n, len(f.rcv.gotUploads()))
	}
	want := []time.Duration{defaultInitialDelay, tickInterval, tickInterval, tickInterval}
	if got := f.ticks.got(); !equalDurations(got, want) {
		t.Fatalf("waits = %v, want %v", got, want)
	}
	if status := f.status(t); status.LastRun != nil || status.Running {
		t.Fatalf("status = %+v", status)
	}
}

func TestRunEnabledRunsOnFirstTickAndAgainAfterTheInterval(t *testing.T) {
	f := newScheduleFixture(t, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.startLoop(t, ctx)

	f.ticks.tick(t) // first tick: always due
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 1 {
		t.Fatalf("first tick: %d runs, want 1", n)
	}
	status := f.status(t)
	if status.LastRun == nil || status.LastRun.Trigger != TriggerSchedule || status.LastSuccessAt == nil {
		t.Fatalf("status after the first run = %+v", status)
	}

	f.clock.set(runNow.Add(4*time.Minute + 59*time.Second))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 1 {
		t.Fatalf("a tick before the interval started a run: %d runs", n)
	}

	f.clock.set(runNow.Add(5 * time.Minute))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 2 {
		t.Fatalf("a tick after the interval: %d runs, want 2", n)
	}

	f.clock.set(runNow.Add(6 * time.Minute))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 2 {
		t.Fatalf("the interval counts from the last scheduled start: %d runs, want 2", n)
	}
}

func TestRunAppliesSettingsChangesAtTheNextTick(t *testing.T) {
	f := newScheduleFixture(t, nil, disable)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.startLoop(t, ctx)

	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 0 {
		t.Fatalf("disabled: %d runs", n)
	}

	f.st.update(func(s *appmodel.UsageExportSettings) { s.Enabled = true })
	f.clock.set(runNow)
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 1 {
		t.Fatalf("enabled at the next tick: %d runs, want 1", n)
	}

	// Five minutes would not be due yet; a one-minute interval is.
	f.st.update(func(s *appmodel.UsageExportSettings) { s.IntervalMinutes = 1 })
	f.clock.set(runNow.Add(time.Minute))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 2 {
		t.Fatalf("a shorter interval at the next tick: %d runs, want 2", n)
	}

	f.st.update(disable)
	f.clock.set(runNow.Add(10 * time.Minute))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 2 {
		t.Fatalf("disabled again: %d runs, want 2", n)
	}
}

func TestRunSkipsAnUnconfiguredExport(t *testing.T) {
	f := newScheduleFixture(t, nil, func(s *appmodel.UsageExportSettings) { s.ServiceKey = "" })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.startLoop(t, ctx)

	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 0 {
		t.Fatalf("an export without a key ran: %d runs", n)
	}
	if status := f.status(t); status.LastRun != nil {
		t.Fatalf("an unconfigured tick recorded a status: %+v", status)
	}
}

func TestRunTickDuringARunStartsNothing(t *testing.T) {
	gate := newGatedAnalytics(false)
	f := newScheduleFixture(t, gate, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.startLoop(t, ctx)

	f.ticks.tick(t)
	<-gate.entered
	if !f.status(t).Running {
		t.Fatal("status does not show the run in progress")
	}

	f.clock.set(runNow.Add(time.Hour))
	f.ticks.tick(t)
	if n := f.rcv.stateRequests(); n != 1 {
		t.Fatalf("a tick during a run started another: %d cursor reads", n)
	}

	close(gate.release)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 1 {
		t.Fatalf("%d runs, want 1", n)
	}
	if status := f.status(t); status.Running || status.LastSuccessAt == nil {
		t.Fatalf("status after the run = %+v", status)
	}
}

func TestRunReturnsOnContextCancel(t *testing.T) {
	f := newScheduleFixture(t, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := f.startLoop(t, ctx)
	cancel()
	<-done
	if n := f.rcv.stateRequests(); n != 0 {
		t.Fatalf("a cancelled loop ran: %d runs", n)
	}
}

func TestRunReturnsWhenStopped(t *testing.T) {
	f := newScheduleFixture(t, nil, nil)
	done := f.startLoop(t, context.Background())
	if err := f.svc.StopAndWait(context.Background()); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	<-done
}

func TestTriggerRejectsASecondRunWhileOneIsInProgress(t *testing.T) {
	gate := newGatedAnalytics(false)
	f := newScheduleFixture(t, gate, nil)
	ctx := context.Background()

	if err := f.svc.Trigger(ctx, ""); err != nil {
		t.Fatalf("first trigger: %v", err)
	}
	<-gate.entered
	if !f.status(t).Running {
		t.Fatal("status does not show the run in progress")
	}
	if err := f.svc.Trigger(ctx, ""); !errors.Is(err, ErrRunInProgress) {
		t.Fatalf("second trigger: %v, want ErrRunInProgress", err)
	}

	close(gate.release)
	f.waitRuns()
	status := f.status(t)
	if status.Running || status.LastRun == nil || status.LastRun.Trigger != TriggerManual || status.LastSuccessAt == nil {
		t.Fatalf("status = %+v", status)
	}
	if n := f.rcv.stateRequests(); n != 1 {
		t.Fatalf("%d runs, want 1", n)
	}
}

func TestTriggerWithoutRunCompletesAndRecordsStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "disabled", enabled: false},
		{name: "enabled", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScheduleFixture(t, nil, func(s *appmodel.UsageExportSettings) { s.Enabled = tc.enabled })
			if err := f.svc.Trigger(context.Background(), ""); err != nil {
				t.Fatalf("trigger: %v", err)
			}
			f.waitRuns()
			if uploads := f.rcv.gotUploads(); len(uploads) != 1 || derefOr(uploads[0].Checkpoint) != "2026-03-10T12:00:00Z" {
				t.Fatalf("uploads = %+v", uploads)
			}
			status := f.status(t)
			if status.Running || status.LastSuccessAt == nil || status.LastError != "" ||
				status.LastRun == nil || status.LastRun.Trigger != TriggerManual || status.LastRun.Hours != 7 {
				t.Fatalf("status = %+v / %+v", status, status.LastRun)
			}
		})
	}
}

func TestManualRunDoesNotMoveTheSchedule(t *testing.T) {
	f := newScheduleFixture(t, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.startLoop(t, ctx)

	f.ticks.tick(t) // the first scheduled run starts at runNow
	f.waitRuns()

	f.clock.set(runNow.Add(2 * time.Minute))
	if err := f.svc.Trigger(context.Background(), ""); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 2 {
		t.Fatalf("%d runs, want the scheduled and the manual one", n)
	}

	f.clock.set(runNow.Add(4*time.Minute + 59*time.Second))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 2 {
		t.Fatalf("a manual run made the schedule due early: %d runs", n)
	}

	f.clock.set(runNow.Add(5 * time.Minute))
	f.ticks.tick(t)
	f.waitRuns()
	if n := f.rcv.stateRequests(); n != 3 {
		t.Fatalf("the interval counts from the last scheduled start, not the manual run: %d runs, want 3", n)
	}
	if run := f.status(t).LastRun; run == nil || run.Trigger != TriggerSchedule {
		t.Fatalf("last run = %+v, want a scheduled one", run)
	}
}

func TestTriggerFromStartsTheWindowThere(t *testing.T) {
	var mu sync.Mutex
	var first int64
	analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if first == 0 {
			first = req.FromMS
		}
		return monitoring.Response{}, nil
	})
	f := newScheduleFixture(t, analytics, nil)
	if err := f.svc.Trigger(context.Background(), "2026-03-09T13:00:00+01:00"); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	f.waitRuns()
	mu.Lock()
	defer mu.Unlock()
	if want := mustTime("2026-03-09T12:00:00Z").UnixMilli(); first != want {
		t.Fatalf("first hour read = %d, want %d", first, want)
	}
	if status := f.status(t); status.LastRun == nil || status.LastRun.Hours != 25 {
		t.Fatalf("status = %+v", status.LastRun)
	}
}

func TestTriggerRejectsBadInput(t *testing.T) {
	tests := []struct {
		name   string
		change func(*appmodel.UsageExportSettings)
		from   string
		want   error
	}{
		{name: "no key", change: func(s *appmodel.UsageExportSettings) { s.ServiceKey = "" }, want: ErrNotConfigured},
		{name: "no url", change: func(s *appmodel.UsageExportSettings) { s.ReceiverBaseURL = "" }, want: ErrNotConfigured},
		{name: "no source", change: func(s *appmodel.UsageExportSettings) { s.Source = "" }, want: ErrNotConfigured},
		{name: "date only", from: "2026-03-01", want: ErrFromMalformed},
		{name: "not on the hour", from: "2026-03-01T00:30:00Z", want: ErrFromMalformed},
		{name: "garbage", from: "yesterday", want: ErrFromMalformed},
		{name: "future", from: "2026-03-10T13:00:00Z", want: ErrFromInFuture},
		{name: "too old", from: "2025-02-03T12:00:00Z", want: ErrFromTooOld},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newScheduleFixture(t, nil, tc.change)
			if err := f.svc.Trigger(context.Background(), tc.from); !errors.Is(err, tc.want) {
				t.Fatalf("trigger: %v, want %v", err, tc.want)
			}
			f.waitRuns()
			if n := f.rcv.stateRequests(); n != 0 || f.svc.isRunning() {
				t.Fatalf("a rejected trigger ran: %d runs", n)
			}
		})
	}
}

func TestStopAndWaitCancelsAnInFlightRun(t *testing.T) {
	gate := newGatedAnalytics(true)
	f := newScheduleFixture(t, gate, nil)
	ctx := context.Background()

	if err := f.svc.Trigger(ctx, ""); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	<-gate.entered
	if err := f.svc.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}

	status := f.status(t)
	if status.Running || status.LastSuccessAt != nil || !strings.Contains(status.LastError, "canceled") {
		t.Fatalf("an interrupted run must record last_error: %+v", status)
	}
	if uploads := f.rcv.gotUploads(); len(uploads) != 0 {
		t.Fatalf("an interrupted run uploaded: %+v", uploads)
	}
	if err := f.svc.Trigger(ctx, ""); !errors.Is(err, ErrStopping) {
		t.Fatalf("trigger after stop: %v, want ErrStopping", err)
	}
	if err := f.svc.StopAndWait(ctx); err != nil {
		t.Fatalf("a second StopAndWait: %v", err)
	}
}

func TestStopAndWaitGivesUpWhenItsContextEnds(t *testing.T) {
	gate := newGatedAnalytics(false) // ignores cancellation
	f := newScheduleFixture(t, gate, nil)
	if err := f.svc.Trigger(context.Background(), ""); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	<-gate.entered

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.svc.StopAndWait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("StopAndWait: %v, want context.Canceled", err)
	}
	if !f.status(t).Running {
		t.Fatal("the stuck run is no longer reported as running")
	}
	close(gate.release)
	f.waitRuns()
	if f.status(t).Running {
		t.Fatal("the run is still reported as running after it finished")
	}
}

func TestServiceSettingsSaveAndStatus(t *testing.T) {
	ctx := context.Background()
	db := testutil.NewStore(t, testutil.NewConfig(t))
	svc := New(db.Settings, nil)

	view, err := svc.Settings(ctx)
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	if view != (SettingsView{IntervalMinutes: defaultIntervalMinutes}) {
		t.Fatalf("defaults = %+v", view)
	}
	status, err := svc.Status(ctx)
	if err != nil || !reflect.DeepEqual(status, Status{}) {
		t.Fatalf("status = %+v, %v", status, err)
	}

	if err := svc.SaveSettings(ctx, SettingsInput{
		Enabled:         true,
		ReceiverBaseURL: "https://billing.example.com/",
		ServiceKey:      testServiceKey,
		Source:          "cpa-main",
		IntervalMinutes: intPtr(15),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	want := SettingsView{Enabled: true, ReceiverBaseURL: "https://billing.example.com", ServiceKeyConfigured: true, Source: "cpa-main", IntervalMinutes: 15, Revision: 1}
	if view, err := svc.Settings(ctx); err != nil || view != want {
		t.Fatalf("reloaded view = %+v, %v", view, err)
	}
	stored, _, err := db.Settings.LoadUsageExportSettings(ctx)
	if err != nil || stored.ServiceKey != testServiceKey {
		t.Fatalf("stored key not kept: %v", err)
	}

	// An empty key keeps the stored one.
	if err := svc.SaveSettings(ctx, SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com/v2", Source: "cpa-main"}); err != nil {
		t.Fatalf("save without a key: %v", err)
	}
	if stored, _, _ := db.Settings.LoadUsageExportSettings(ctx); stored.ServiceKey != testServiceKey {
		t.Fatal("an empty key dropped the stored one")
	}

	// A rejected change leaves the stored settings alone.
	err = svc.SaveSettings(ctx, SettingsInput{Enabled: true, ReceiverBaseURL: "https://other.example.com", Source: "cpa-main"})
	var settingsErr *SettingsError
	if !errors.As(err, &settingsErr) || settingsErr.Code != CodeServiceKeyRequiredForNewReceiver {
		t.Fatalf("changed origin without a key: %v", err)
	}
	if stored, _, _ := db.Settings.LoadUsageExportSettings(ctx); stored.ReceiverBaseURL != "https://billing.example.com/v2" {
		t.Fatalf("a rejected save changed the stored URL to %q", stored.ReceiverBaseURL)
	}
}

// TestServiceSaveSettingsRefusesAStaleRevision covers two forms opened on the
// same settings: once one saves, the other's save, based on the older
// revision, is refused instead of writing the old values back.
func TestServiceSaveSettingsRefusesAStaleRevision(t *testing.T) {
	ctx := context.Background()
	db := testutil.NewStore(t, testutil.NewConfig(t))
	svc := New(db.Settings, nil)
	enabled := SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com", ServiceKey: testServiceKey, Source: "cpa-main", IntervalMinutes: intPtr(5)}
	if err := svc.SaveSettings(ctx, enabled); err != nil {
		t.Fatalf("save: %v", err)
	}
	view, _ := svc.Settings(ctx)
	opened := view.Revision

	// One operator disables the export.
	disable := SettingsInput{Enabled: false, ReceiverBaseURL: "https://billing.example.com", Source: "cpa-main", IntervalMinutes: intPtr(5), Revision: &opened}
	if err := svc.SaveSettings(ctx, disable); err != nil {
		t.Fatalf("disable: %v", err)
	}
	// The other, still on the enabled settings, changes only the interval.
	stale := SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com", Source: "cpa-main", IntervalMinutes: intPtr(30), Revision: &opened}
	if err := svc.SaveSettings(ctx, stale); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("stale save: err = %v, want ErrSettingsChanged", err)
	}
	view, _ = svc.Settings(ctx)
	if view.Enabled || view.IntervalMinutes != 5 || view.Revision != opened+1 {
		t.Fatalf("after the refused save: %+v", view)
	}

	// Based on the latest revision, the same change is saved.
	stale.Enabled, stale.Revision = false, &view.Revision
	if err := svc.SaveSettings(ctx, stale); err != nil {
		t.Fatalf("save on the latest revision: %v", err)
	}
	if view, _ := svc.Settings(ctx); view.IntervalMinutes != 30 || view.Revision != opened+2 {
		t.Fatalf("after the save: %+v", view)
	}
}
