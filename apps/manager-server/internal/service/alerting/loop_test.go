package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// failsafe bounds every wait on the loop; a test that hits it has hung.
const failsafe = 5 * time.Second

// gateNotifier records messages but holds every Send until release is
// closed. With honourCtx it gives up when the send context is cancelled;
// without it the send hangs regardless, like a stuck network call.
type gateNotifier struct {
	mu        sync.Mutex
	messages  []Message
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
	honourCtx bool
}

func newGateNotifier(honourCtx bool) *gateNotifier {
	return &gateNotifier{entered: make(chan struct{}, 16), release: make(chan struct{}), honourCtx: honourCtx}
}

func (n *gateNotifier) Send(ctx context.Context, msg Message) error {
	select {
	case n.entered <- struct{}{}:
	default:
	}
	if n.honourCtx {
		select {
		case <-n.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		<-n.release
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messages = append(n.messages, msg)
	return nil
}

func (n *gateNotifier) open() { n.once.Do(func() { close(n.release) }) }

func (n *gateNotifier) texts() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]string, 0, len(n.messages))
	for _, m := range n.messages {
		out = append(out, m.Text)
	}
	return out
}

func (n *gateNotifier) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-n.entered:
	case <-time.After(failsafe):
		t.Fatal("the notifier was never called")
	}
}

// loopRun is a Service running its Run loop in the background.
type loopRun struct {
	t      *testing.T
	svc    *Service
	ticks  chan struct{}
	cancel context.CancelFunc
	done   chan struct{}
}

// startRun starts svc.Run and reports every finished round on ticks. The
// cleanup opens gate (when given) before waiting for Run to return.
func startRun(t *testing.T, svc *Service, gate *gateNotifier) *loopRun {
	t.Helper()
	r := &loopRun{t: t, svc: svc, ticks: make(chan struct{}, 64), done: make(chan struct{})}
	svc.afterTick = func() {
		select {
		case r.ticks <- struct{}{}:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() {
		svc.Run(ctx)
		close(r.done)
	}()
	t.Cleanup(func() {
		if gate != nil {
			gate.open()
		}
		cancel()
		select {
		case <-r.done:
		case <-time.After(failsafe):
			t.Error("Run did not return")
		}
	})
	return r
}

func (r *loopRun) waitTick() {
	r.t.Helper()
	select {
	case <-r.ticks:
	case <-time.After(failsafe):
		r.t.Fatal("no evaluation round finished")
	}
}

func (r *loopRun) waitDone() {
	r.t.Helper()
	select {
	case <-r.done:
	case <-time.After(failsafe):
		r.t.Fatal("Run did not return")
	}
}

// serviceWith builds a service over the harness store with notifier n, as a
// process start would.
func (h *harness) serviceWith(n Notifier) *Service {
	s := newService(h.store, h.resolver, func(appmodel.AlertSettings) Notifier { return n }, h.clock.Now)
	s.loc = time.UTC
	s.restore()
	return s
}

// persistedState decodes the stored alert state into an engine.
func (h *harness) persistedState() (*Engine, []byte) {
	h.t.Helper()
	h.store.mu.Lock()
	raw := append([]byte(nil), h.store.state...)
	h.store.mu.Unlock()
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		h.t.Fatalf("decode the persisted state: %v", err)
	}
	return NewEngine(state), raw
}

func TestLoop_EventsDuringTickGiveOneFallbackMessage(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	gate := newGateNotifier(false)
	svc := h.serviceWith(gate)
	run := startRun(t, svc, gate)
	run.waitTick() // the first round adopts and loads the routing profiles

	ctx := context.Background()
	svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
	gate.waitEntered(t) // the woken round is now sending the opening

	// More fallback events and status reads race the in-flight round; none
	// of them may block on it.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
				_ = svc.Status()
			}
		}()
	}
	waitGroup(t, &wg)

	gate.open()
	run.waitTick()
	svc.UpdateRuntimeConfig(ctx, collector.RuntimeConfig{})
	run.waitTick()

	msgs := gate.texts()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "Claude API") {
		t.Fatalf("messages = %q, want one fallback opening", msgs)
	}
	h.svc = svc
	h.requireFiring("fallback:claude=warning")
	svc.detectorMu.Lock()
	episode := svc.fallback.State().Episodes[ProviderClaude]
	svc.detectorMu.Unlock()
	if episode.RequestCount != 161 {
		t.Fatalf("episode request count = %d, want 161: an event was dropped", episode.RequestCount)
	}
	h.assertClean()
}

func TestLoop_HandleUsageEventsNeverBlocksOnFullWake(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"))
	h.tick() // loads the routing profiles; nothing reads the wake channel

	h.svc.wake <- struct{}{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx := context.Background()
		for i := 0; i < 50; i++ {
			// Every batch opens a new episode after the quiet time: each one
			// wants to wake Run.
			h.clock.Advance(16 * time.Minute)
			h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
			h.svc.UpdateRuntimeConfig(ctx, collector.RuntimeConfig{})
		}
	}()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatal("HandleUsageEvents blocked on a full wake channel")
	}
	if got := len(h.svc.wake); got != 1 {
		t.Fatalf("queued wakes = %d, want 1", got)
	}
	if !h.svc.pollRequested.Load() {
		t.Fatal("UpdateRuntimeConfig did not request a poll")
	}
}

func TestLoop_WakeTriggersEvaluation(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	run := startRun(t, h.svc, nil)
	run.waitTick()
	polls := h.cpa.requestCount()
	if polls == 0 {
		t.Fatal("the first round did not poll CPA")
	}
	ctx := context.Background()

	// An opened fallback episode wakes Run, which evaluates at once from the
	// fresh cached data without a new poll.
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
	run.waitTick()
	h.requireMessages(1)
	if got := h.cpa.requestCount(); got != polls {
		t.Fatalf("an event wake with a fresh poll polled CPA: %d requests, want %d", got, polls)
	}

	// A runtime config change always polls.
	h.svc.UpdateRuntimeConfig(ctx, collector.RuntimeConfig{})
	run.waitTick()
	afterConfig := h.cpa.requestCount()
	if afterConfig <= polls {
		t.Fatal("a runtime config wake did not poll CPA")
	}

	// An event wake polls when the last poll is a tick interval old.
	h.clock.Advance(TickInterval)
	h.svc.signal(false)
	run.waitTick()
	if got := h.cpa.requestCount(); got <= afterConfig {
		t.Fatal("an event wake with a stale poll did not poll CPA")
	}

	// Down failures reported between rounds are evaluated by the next one.
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.clock.Advance(10 * time.Minute)
	h.svc.signal(false)
	run.waitTick()
	h.requireFiring("down:claude:a=critical", "fallback:claude=warning")
	h.requireMessages(2)
	h.assertClean()
}

func TestLoop_StopAndWaitPersistsWithinDeadlineWhileSendHangs(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	gate := newGateNotifier(false) // ignores cancellation
	svc := h.serviceWith(gate)
	run := startRun(t, svc, gate)
	run.waitTick()

	ctx := context.Background()
	svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
	gate.waitEntered(t)
	// Failures observed while the send hangs exist only in the detector
	// until the final write.
	svc.HandleUsageEvents(ctx, collector.RuntimeConfig{}, failureEvents("a", h.clock.Now(), http.StatusServiceUnavailable, http.StatusServiceUnavailable))

	const timeout = 300 * time.Millisecond
	stopCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	deadline, _ := stopCtx.Deadline()
	err := svc.StopAndWait(stopCtx)
	if late := time.Since(deadline); late > 250*time.Millisecond {
		t.Fatalf("StopAndWait returned %v after its deadline", late)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("StopAndWait error = %v, want deadline exceeded", err)
	}

	engine, raw := h.persistedState()
	if engine.PendingCount() != 1 {
		t.Fatalf("persisted pending = %d, want the unsent fallback opening", engine.PendingCount())
	}
	var down DownState
	if err := engine.DetectorState(downDetectorName, &down); err != nil {
		t.Fatalf("persisted down state unreadable: %v", err)
	}
	if entry, ok := down.Credentials["a"]; !ok || entry.Failures != 2 {
		t.Fatalf("persisted down state = %+v, want 2 failures on a", down.Credentials)
	}

	if err := svc.StopAndWait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("second StopAndWait error = %v, want ErrStopped", err)
	}

	// The abandoned round finishes later but must not overwrite the final
	// write.
	gate.open()
	run.waitDone()
	if _, after := h.persistedState(); !bytes.Equal(after, raw) {
		t.Fatal("a round finishing after StopAndWait rewrote the state")
	}
	h.svc = svc
	h.assertClean()
}

func TestLoop_StopAndWaitLetsInFlightSendFinish(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"))
	gate := newGateNotifier(true)
	svc := h.serviceWith(gate)
	run := startRun(t, svc, gate)
	run.waitTick()

	svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
	gate.waitEntered(t)
	go gate.open()

	stopCtx, cancel := context.WithTimeout(context.Background(), failsafe)
	defer cancel()
	if err := svc.StopAndWait(stopCtx); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	run.waitDone()
	if got := gate.texts(); len(got) != 1 {
		t.Fatalf("messages = %q, want the in-flight opening delivered", got)
	}
	engine, _ := h.persistedState()
	if engine.PendingCount() != 0 {
		t.Fatalf("persisted pending = %d, want 0 after the send finished", engine.PendingCount())
	}
	history := engine.History()
	if len(history) == 0 || !history[len(history)-1].Sent {
		t.Fatalf("persisted history = %+v, want the opening marked sent", history)
	}
}

func TestLoop_StopAndWaitCancelsSendAtDeadlineAndRetriesAfterRestart(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"))
	gate := newGateNotifier(true)
	svc := h.serviceWith(gate)
	run := startRun(t, svc, gate)
	run.waitTick()

	svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 1))
	gate.waitEntered(t)

	stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := svc.StopAndWait(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("StopAndWait error = %v, want deadline exceeded", err)
	}
	// The cancelled send unwinds the round, so Run returns on its own.
	run.waitDone()
	if got := gate.texts(); len(got) != 0 {
		t.Fatalf("messages = %q, want none delivered", got)
	}

	// After a restart the pending opening is delivered once.
	h.svc = h.newService()
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Claude API") {
		t.Fatalf("retried message = %q, want the fallback opening", msgs[0])
	}
	h.tick()
	h.requireMessages(1)
	h.assertClean()
}

func TestLoop_StopAndWaitWithoutRunPersistsDetectorState(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"))
	h.tick()
	h.svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{}, failureEvents("a", h.clock.Now(), http.StatusBadGateway))

	if err := h.svc.StopAndWait(context.Background()); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	engine, _ := h.persistedState()
	var down DownState
	if err := engine.DetectorState(downDetectorName, &down); err != nil || down.Credentials["a"].Failures != 1 {
		t.Fatalf("persisted down state = %+v (err %v), want 1 failure on a", down.Credentials, err)
	}

	// Run after a stop returns at once.
	returned := make(chan struct{})
	go func() {
		h.svc.Run(context.Background())
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(failsafe):
		t.Fatal("Run after StopAndWait did not return")
	}
}

// stallingStore is a memStore whose next state save, once armed, hangs
// until its context is cancelled, like a write stuck on a locked database.
type stallingStore struct {
	*memStore
	stallNext chan struct{}
	entered   chan struct{}
}

func (s *stallingStore) SaveAlertState(ctx context.Context, data []byte) error {
	select {
	case <-s.stallNext:
		close(s.entered)
		<-ctx.Done()
		return ctx.Err()
	default:
		return s.memStore.SaveAlertState(ctx, data)
	}
}

func TestLoop_StopAndWaitCancelsAStalledSettingsSaveWrite(t *testing.T) {
	h := newHarness(t)
	h.tick()
	store := &stallingStore{memStore: h.store, stallNext: make(chan struct{}, 1), entered: make(chan struct{})}
	h.svc.store = store
	view, err := h.svc.Settings(context.Background())
	if err != nil {
		t.Fatalf("Settings: %v", err)
	}

	// The settings save's state write hangs on a request context that is
	// never cancelled; StopAndWait must still get its final write in.
	store.stallNext <- struct{}{}
	saved := make(chan error, 1)
	go func() {
		_, err := h.svc.SaveSettings(context.Background(), SettingsInput{Enabled: true, ChatID: testChatID, Revision: int64Ptr(view.Revision)})
		saved <- err
	}()
	select {
	case <-store.entered:
	case <-time.After(failsafe):
		t.Fatal("the settings save never wrote the state")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- h.svc.StopAndWait(ctx) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("StopAndWait: %v", err)
		}
	case <-time.After(failsafe):
		t.Fatal("StopAndWait waited for the stalled settings save write")
	}
	if err := <-saved; err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	engine, _ := h.persistedState()
	if engine.SettingsRevision() != view.Revision+1 {
		t.Fatalf("final state revision = %d, want the saved %d", engine.SettingsRevision(), view.Revision+1)
	}
}

func TestLoop_RunReturnsOnContextCancel(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"))
	run := startRun(t, h.svc, nil)
	run.waitTick()
	run.cancel()
	run.waitDone()

	// StopAndWait after Run returned on its own only writes the final state.
	if err := h.svc.StopAndWait(context.Background()); err != nil {
		t.Fatalf("StopAndWait after Run returned: %v", err)
	}
}

func waitGroup(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(failsafe):
		t.Fatal("event intake blocked on the in-flight round")
	}
}
