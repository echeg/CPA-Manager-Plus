package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/managerconfig"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

var serviceT0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// --- fakes ------------------------------------------------------------------

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// memStore is an in-memory Store. failSaves fails the next state saves,
// loadStateErr fails the state load and loadSettingsErr the settings load;
// onLoadState and onSaveState, when set, run at the start of every state load
// and save.
type memStore struct {
	mu              sync.Mutex
	settings        appmodel.AlertSettings
	hasSettings     bool
	state           []byte
	stateSaves      int
	failSaves       int
	loadStateErr    error
	loadSettingsErr error
	onLoadState     func()
	onSaveState     func()
}

func (m *memStore) LoadAlertSettings(context.Context) (appmodel.AlertSettings, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadSettingsErr != nil {
		return appmodel.AlertSettings{}, false, m.loadSettingsErr
	}
	return m.settings, m.hasSettings, nil
}

func (m *memStore) SaveAlertSettings(_ context.Context, settings appmodel.AlertSettings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings, m.hasSettings = settings, true
	return nil
}

func (m *memStore) LoadAlertState(context.Context) ([]byte, error) {
	m.mu.Lock()
	hook := m.onLoadState
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadStateErr != nil {
		return nil, m.loadStateErr
	}
	return append([]byte(nil), m.state...), nil
}

func (m *memStore) SaveAlertState(_ context.Context, data []byte) error {
	m.mu.Lock()
	hook := m.onSaveState
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSaves > 0 {
		m.failSaves--
		return errors.New("disk full")
	}
	m.state = append([]byte(nil), data...)
	m.stateSaves++
	return nil
}

// persisted decodes the saved state.
func (m *memStore) persisted(t *testing.T) State {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	var state State
	if err := json.Unmarshal(m.state, &state); err != nil {
		t.Fatalf("decode the saved state: %v", err)
	}
	return state
}

func (m *memStore) update(fn func(*appmodel.AlertSettings)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(&m.settings)
	m.hasSettings = true
}

// recordingNotifier records delivered messages; failNext makes the next
// sends fail with an error that echoes the token, as a careless notifier
// might. onSend, when set, runs at the start of every send.
type recordingNotifier struct {
	mu       sync.Mutex
	token    string
	messages []Message
	attempts int
	failNext int
	onSend   func()
}

func (n *recordingNotifier) Send(_ context.Context, msg Message) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.onSend != nil {
		n.onSend()
	}
	n.attempts++
	if n.failNext > 0 {
		n.failNext--
		return fmt.Errorf("POST https://api.telegram.org/bot%s/sendMessage: connection reset", n.token)
	}
	n.messages = append(n.messages, msg)
	return nil
}

func (n *recordingNotifier) texts() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]string, 0, len(n.messages))
	for _, m := range n.messages {
		out = append(out, m.Text)
	}
	return out
}

type staticResolver struct {
	mu    sync.Mutex
	setup appmodel.Setup
	ok    bool
	// onResolve, when set, runs once after the next resolve has read the
	// setup, before the round uses it.
	onResolve func()
}

func (r *staticResolver) ResolveSetup(context.Context) (appmodel.Setup, bool, error) {
	r.mu.Lock()
	setup, ok, hook := r.setup, r.ok, r.onResolve
	r.onResolve = nil
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return setup, ok, nil
}

func (r *staticResolver) set(baseURL string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setup = appmodel.Setup{CPAUpstreamURL: baseURL, ManagementKey: testManagementKey}
	r.ok = true
}

// cpaStub serves /v8/management/credentials and /routing/profiles from
// mutable state. The routing profiles carry a raw client key.
// cpaStub serves the CPA management API. down answers every request with
// 503; routingDown answers the routing profiles with 500. onCredentials, when
// set, runs before a credentials request is answered.
type cpaStub struct {
	server        *httptest.Server
	mu            sync.Mutex
	credentials   []map[string]any
	routing       map[string]any
	requests      int
	down          bool
	routingDown   bool
	onCredentials func()
}

func newCPAStub(t *testing.T) *cpaStub {
	t.Helper()
	stub := &cpaStub{routing: defaultRouting()}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		hook := stub.onCredentials
		stub.mu.Unlock()
		if hook != nil && r.URL.Path == credentialsPath {
			hook()
		}
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.requests++
		if r.Header.Get("Authorization") != "Bearer "+testManagementKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if stub.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if stub.routingDown && r.URL.Path == routingProfilesPath {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var payload any
		switch r.URL.Path {
		case credentialsPath:
			payload = map[string]any{"files": stub.credentials}
		case routingProfilesPath:
			payload = stub.routing
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *cpaStub) URL() string { return s.server.URL }

func (s *cpaStub) setCredentials(credentials ...map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credentials = credentials
}

func (s *cpaStub) setDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

func (s *cpaStub) setRoutingDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routingDown = down
}

func (s *cpaStub) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func defaultRouting() map[string]any {
	return map[string]any{
		"shared": map[string]any{"providers": map[string]any{
			"claude": map[string]any{"mode": "subscription", "api-credential": "claude-api", "fallback": map[string]any{"target": "api"}},
		}},
		"keys": []any{map[string]any{"key": testRawClientKey, "profile": map[string]any{"providers": map[string]any{}}}},
		"api_credentials": map[string]any{
			"claude": []any{map[string]any{"auth_index": "claude-api", "label": "Claude API"}},
		},
	}
}

func subscriptionCred(provider, authIndex string) map[string]any {
	return map[string]any{
		"auth_index":   authIndex,
		"provider":     provider,
		"label":        "Label " + authIndex,
		"account_type": "oauth",
		"status":       "active",
	}
}

func blockedCred(provider, authIndex string, retryAt time.Time) map[string]any {
	c := subscriptionCred(provider, authIndex)
	c["status"] = "error"
	c["unavailable"] = true
	c["quota_blocked"] = true
	c["next_retry_after"] = retryAt.UTC().Format(time.RFC3339)
	return c
}

func claudeWeeklyCred(authIndex string, usedPercent float64, reset, observedAt time.Time) map[string]any {
	c := subscriptionCred(ProviderClaude, authIndex)
	c["quota"] = map[string]any{
		"observed_at": observedAt.UTC().Format(time.RFC3339),
		"signals": map[string]any{
			"Anthropic-Ratelimit-Unified-7d-Utilization": fmt.Sprintf("%.4f", usedPercent/100),
			"Anthropic-Ratelimit-Unified-7d-Reset":       fmt.Sprintf("%d", reset.Unix()),
		},
	}
	return c
}

// --- harness ----------------------------------------------------------------

type harness struct {
	t        *testing.T
	clock    *fakeClock
	store    *memStore
	notifier *recordingNotifier
	cpa      *cpaStub
	resolver *staticResolver
	logs     *testutil.LogCapture
	svc      *Service
}

func enabledAlertSettings() appmodel.AlertSettings {
	s := defaultSettings()
	s.Enabled = true
	s.BotToken = testBotToken
	s.ChatID = testChatID
	s.Language = LanguageEN
	s.Revision = 1
	return s
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		t:        t,
		logs:     captureLogs(t),
		clock:    &fakeClock{now: serviceT0},
		store:    &memStore{settings: enabledAlertSettings(), hasSettings: true},
		notifier: &recordingNotifier{token: testBotToken},
		cpa:      newCPAStub(t),
		resolver: &staticResolver{},
	}
	h.resolver.set(h.cpa.URL())
	h.svc = h.newService()
	return h
}

// newService builds a service over the harness store, as a process start
// would: restoring the persisted state.
func (h *harness) newService() *Service {
	s := newService(h.store, h.resolver, func(appmodel.AlertSettings) Notifier { return h.notifier }, h.clock.Now)
	s.loc = time.UTC
	s.restore()
	return s
}

func (h *harness) tick() {
	h.t.Helper()
	if err := h.svc.Tick(context.Background()); err != nil {
		h.t.Fatalf("Tick: %v", err)
	}
}

func (h *harness) requireMessages(want int) []string {
	h.t.Helper()
	got := h.notifier.texts()
	if len(got) != want {
		h.t.Fatalf("got %d messages, want %d: %q", len(got), want, got)
	}
	return got
}

func (h *harness) requireFiring(want ...string) {
	h.t.Helper()
	var got []string
	for _, f := range h.svc.Status().Firing {
		got = append(got, f.Key+"="+f.Severity)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		h.t.Fatalf("firing = %v, want %v", got, want)
	}
}

func (h *harness) historyTransitions() []string {
	var out []string
	history := h.svc.Status().History
	for i := len(history) - 1; i >= 0; i-- {
		out = append(out, history[i].Key+":"+history[i].Transition)
	}
	return out
}

// assertClean checks logs, status JSON, messages and the persisted state for
// the bot token, the management key and the raw client key.
func (h *harness) assertClean() {
	h.t.Helper()
	status, err := json.Marshal(h.svc.Status())
	if err != nil {
		h.t.Fatalf("marshal status: %v", err)
	}
	h.store.mu.Lock()
	state := string(h.store.state)
	h.store.mu.Unlock()
	haystacks := append([]string{string(status), state}, h.notifier.texts()...)
	assertNoSecrets(h.t, haystacks, testBotToken, testManagementKey, testRawClientKey)
}

func failureEvents(authIndex string, at time.Time, statuses ...int) []usage.Event {
	events := make([]usage.Event, 0, len(statuses))
	for i, status := range statuses {
		events = append(events, usage.Event{
			Provider:          ProviderClaude,
			AuthType:          AuthTypeOAuth,
			AuthIndex:         authIndex,
			AuthLabelSnapshot: "Label " + authIndex,
			TimestampMS:       at.Add(time.Duration(i) * time.Minute).UnixMilli(),
			Failed:            status != http.StatusOK,
			FailStatusCode:    status,
			FailSummary:       "upstream said no",
		})
	}
	return events
}

func fallbackEvents(at time.Time, count int) []usage.Event {
	events := make([]usage.Event, 0, count)
	for i := 0; i < count; i++ {
		events = append(events, usage.Event{
			Provider:    ProviderClaude,
			AuthType:    AuthTypeAPIKey,
			AuthIndex:   "claude-api",
			APIKeyHash:  usage.HashAPIKey("some-other-client-key"),
			TimestampMS: at.UnixMilli(),
		})
	}
	return events
}

// --- acceptance tests -------------------------------------------------------

func TestAcceptance_DownOneAlertOneRecovery(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "claude-a"), subscriptionCred(ProviderClaude, "claude-b"))
	h.tick() // first start: adopts the healthy state silently
	h.requireMessages(0)

	// A token refresh pattern never fires.
	h.svc.observeEvents(failureEvents("claude-b", serviceT0, http.StatusUnauthorized, http.StatusOK))
	h.svc.observeEvents(failureEvents("claude-a", serviceT0.Add(time.Minute), http.StatusUnauthorized, http.StatusBadGateway, http.StatusUnauthorized))
	h.clock.Advance(5 * time.Minute)
	h.tick() // first failure only 4 min old
	h.requireMessages(0)

	h.clock.Advance(2 * time.Minute)
	h.tick()
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Label claude-a") {
		t.Fatalf("down message does not name the credential: %q", msgs[0])
	}
	h.requireFiring("down:claude:claude-a=critical")

	h.svc.observeEvents(failureEvents("claude-a", serviceT0.Add(8*time.Minute), http.StatusOK))
	h.clock.Advance(time.Minute)
	h.tick()
	h.tick()
	h.requireMessages(2)
	h.requireFiring()
	if got := strings.Join(h.historyTransitions(), ","); got != "down:claude:claude-a:fired,down:claude:claude-a:resolved" {
		t.Fatalf("history = %s", got)
	}
	h.assertClean()
}

func TestAcceptance_CapacityAlertEscalateDeescalateRecover(t *testing.T) {
	h := newHarness(t)
	// An entirely blocked pool also forecasts "empty now"; keep this test to
	// the capacity kind.
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	retry := serviceT0.Add(6 * time.Hour)
	a, b, c := subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"), subscriptionCred(ProviderClaude, "c")
	h.cpa.setCredentials(a, b, c)
	h.tick()

	steps := []struct {
		credentials []map[string]any
		firing      []string
	}{
		{[]map[string]any{a, blockedCred(ProviderClaude, "b", retry), blockedCred(ProviderClaude, "c", retry.Add(time.Hour))}, []string{"capacity:claude=warning"}},
		{[]map[string]any{blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry), blockedCred(ProviderClaude, "c", retry)}, []string{"capacity:claude=critical"}},
		{[]map[string]any{a, blockedCred(ProviderClaude, "b", retry), blockedCred(ProviderClaude, "c", retry)}, []string{"capacity:claude=warning"}},
		{[]map[string]any{a, b, c}, nil},
	}
	for i, step := range steps {
		h.clock.Advance(time.Minute)
		h.cpa.setCredentials(step.credentials...)
		h.tick()
		h.tick() // an unchanged state sends nothing
		h.requireMessages(i + 1)
		h.requireFiring(step.firing...)
	}
	want := "capacity:claude:fired,capacity:claude:escalated,capacity:claude:deescalated,capacity:claude:resolved"
	if got := strings.Join(h.historyTransitions(), ","); got != want {
		t.Fatalf("history = %s, want %s", got, want)
	}
	msgs := h.notifier.texts()
	if !strings.Contains(msgs[0], "1 of 3 subscriptions available") || !strings.Contains(msgs[3], "3 of 3 subscriptions available") {
		t.Fatalf("capacity messages lack the counts: %q", msgs)
	}
	h.assertClean()
}

func TestAcceptance_ForecastFiresUnderHorizon(t *testing.T) {
	h := newHarness(t)
	reset := serviceT0.Add(6 * 24 * time.Hour)
	// Two credentials burn 5 points per hour from 10%: the pool lasts 18 h at
	// first and falls under the 12 h horizon once used passes 40%.
	used := 10.0
	tickAt := func() {
		now := h.clock.Now()
		h.cpa.setCredentials(claudeWeeklyCred("a", used, reset, now), claudeWeeklyCred("b", used, reset, now))
		h.tick()
	}
	tickAt()
	if got := h.svc.Status().Forecast.Claude.State; got != ForecastInsufficientData {
		t.Fatalf("forecast before warm-up = %s", got)
	}
	for i := 0; i < 28; i++ { // 7 h in 15-min steps: used reaches 45%
		h.clock.Advance(15 * time.Minute)
		used += 1.25
		tickAt()
	}
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Claude") {
		t.Fatalf("forecast message = %q", msgs[0])
	}
	h.requireFiring("forecast:claude=warning")
	forecast := h.svc.Status().Forecast.Claude
	if forecast.State != ForecastOK || forecast.EtaMS == 0 || forecast.BurnPerHour != 5 {
		t.Fatalf("status forecast = %+v", forecast)
	}
	if got := forecast.EtaMS - h.clock.Now().UnixMilli(); got > (12 * time.Hour).Milliseconds() {
		t.Fatalf("ETA %v is beyond the horizon", time.Duration(got)*time.Millisecond)
	}
	if codex := h.svc.Status().Forecast.Codex; codex.State != ForecastInsufficientData {
		t.Fatalf("codex forecast without credentials = %+v", codex)
	}

	// Usage stops: the 6 h slope eases off and the ETA moves just past the
	// horizon, inside the 1.2 h resolve margin, so the alert holds without a
	// message. Once the ETA is past the margin it resolves.
	for i := 0; i < 3; i++ {
		h.clock.Advance(15 * time.Minute)
		tickAt()
	}
	if got := h.svc.Status().Forecast.Claude.State; got != ForecastNotWithinHorizon {
		t.Fatalf("forecast inside the resolve margin = %s", got)
	}
	h.requireMessages(1)
	h.requireFiring("forecast:claude=warning")
	h.clock.Advance(15 * time.Minute)
	tickAt()
	h.requireMessages(2)
	h.requireFiring()
	h.assertClean()
}

func TestAcceptance_FallbackOpenAndCloseAfterQuiet(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick() // adopts and loads the routing profiles

	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 2))
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Claude API") {
		t.Fatalf("fallback message does not name the target: %q", msgs[0])
	}

	h.clock.Advance(10 * time.Minute)
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 3))
	h.tick()
	h.requireMessages(1)

	h.clock.Advance(14 * time.Minute)
	h.tick() // 14 min quiet: still open
	h.requireMessages(1)
	h.clock.Advance(2 * time.Minute)
	h.tick()
	msgs = h.requireMessages(2)
	if !strings.Contains(msgs[1], "5") {
		t.Fatalf("fallback close message lacks the request count: %q", msgs[1])
	}
	h.requireFiring()
	h.assertClean()
}

func TestAcceptance_RestartNoDuplicate(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.svc.observeEvents(failureEvents("a", serviceT0, http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusServiceUnavailable))
	h.svc.observeEvents(fallbackEvents(serviceT0.Add(9*time.Minute), 1))
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(2)
	h.requireFiring("down:claude:a=critical", "fallback:claude=warning")

	// The process restarts mid-firing: the down counters and the fallback
	// episode come back from the persisted state.
	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	h.tick()
	h.tick()
	h.requireMessages(2)
	h.requireFiring("down:claude:a=critical", "fallback:claude=warning")

	h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusOK))
	h.clock.Advance(15 * time.Minute)
	h.tick()
	h.requireMessages(4) // one recovery each, no repeat of the openings
	h.requireFiring()
	h.assertClean()
}

func TestAcceptance_EnableAdoptsSilently(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = false })
	h.store.state = []byte(`{"firing":[],"pending":[],"history":[],"next_id":1}`)
	h.svc = h.newService()
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)))

	h.tick()
	h.tick()
	if got := h.cpa.requestCount(); got != 0 {
		t.Fatalf("a disabled service polled CPA %d times", got)
	}

	h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = true })
	h.tick()
	h.requireMessages(0)
	// The empty pool is also adopted as a forecast that ran out.
	h.requireFiring("capacity:claude=critical", "forecast:claude=warning")

	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.requireMessages(1)                       // the adopted capacity condition still resolves
	h.requireFiring("forecast:claude=warning") // the forecast waits for coverage
	h.assertClean()
}

func TestAcceptance_KindToggleOffSuppresses(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Capacity, s.Kinds.Forecast = false, false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	h.tick()
	h.requireMessages(0)
	h.requireFiring()

	// Other kinds keep working while capacity is off.
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1))
	h.tick()
	h.requireMessages(1)

	// Turning the kind back on adopts the current pool state silently.
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Capacity = true })
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(1)
	h.requireFiring("capacity:claude=critical", "fallback:claude=warning")
	h.assertClean()
}

func TestAcceptance_SendFailureRetriedNextTick(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
		subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
	h.tick()

	// Both pools reach the threshold on one tick: two transitions, Claude
	// first. The first send fails, which stops the round.
	var pendingAtFirstSend int
	h.notifier.onSend = func() {
		if h.notifier.attempts == 0 {
			pendingAtFirstSend = len(h.store.persisted(t).Pending)
		}
	}
	h.notifier.failNext = 1
	h.clock.Advance(time.Minute)
	retry := serviceT0.Add(time.Hour)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), subscriptionCred(ProviderClaude, "b"),
		blockedCred(ProviderCodex, "x", retry), subscriptionCred(ProviderCodex, "y"))
	h.tick()
	h.requireMessages(0)
	if pendingAtFirstSend != 2 {
		t.Fatalf("pending transitions persisted before the first send = %d, want 2", pendingAtFirstSend)
	}
	if h.notifier.attempts != 1 {
		t.Fatalf("notifier attempts = %d, want 1: a failed send stops the round", h.notifier.attempts)
	}
	status := h.svc.Status()
	if status.PendingCount != 2 || status.LastSend.OK || status.LastSend.Error == "" {
		t.Fatalf("status after a failed send = %+v", status)
	}
	// A transition that is being retried is pending, not failed.
	for _, entry := range status.History {
		if entry.Sent || entry.SendError != "" {
			t.Fatalf("history after a failed send = %+v", status.History)
		}
	}

	h.clock.Advance(time.Minute)
	h.tick()
	msgs := h.requireMessages(2)
	if !strings.Contains(msgs[0], "Claude") || !strings.Contains(msgs[1], "Codex") {
		t.Fatalf("retried messages out of order: %q", msgs)
	}
	status = h.svc.Status()
	if status.PendingCount != 0 || !status.LastSend.OK {
		t.Fatalf("status after the retry = %+v", status)
	}
	for _, entry := range status.History {
		if !entry.Sent || entry.SendError != "" {
			t.Fatalf("history after the retry = %+v", status.History)
		}
	}
	if h.notifier.attempts != 3 {
		t.Fatalf("notifier attempts = %d, want 3", h.notifier.attempts)
	}
	h.assertClean()
}

func TestServiceEventRoundKeepsPollKinds(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	h.tick()
	h.requireMessages(1)
	h.requireFiring("capacity:claude=critical")

	// A round woken by usage events does not poll CPA: capacity has no data
	// on it and must neither resolve nor re-fire.
	requests := h.cpa.requestCount()
	h.clock.Advance(10 * time.Second)
	if err := h.svc.tick(context.Background(), false); err != nil {
		t.Fatalf("event round: %v", err)
	}
	if got := h.cpa.requestCount(); got != requests {
		t.Fatalf("an event round polled CPA (%d requests)", got-requests)
	}
	h.requireMessages(1)
	h.requireFiring("capacity:claude=critical")
	h.assertClean()
}

func TestServiceStateSaveFailureIsRetried(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	h.store.mu.Lock()
	h.store.failSaves = 1
	h.store.mu.Unlock()
	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	err := h.svc.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "saving the alert state") {
		t.Fatalf("Tick with a failing store = %v, want a save error", err)
	}
	if got := h.store.persisted(t).Firing; len(got) != 0 {
		t.Fatalf("a failed save changed the stored state: %+v", got)
	}
	// An alert that is not saved as pending is not sent: after a crash the
	// restored state would not know it, and its recovery would never come.
	h.requireMessages(0)

	// The state stays unsaved, so the next tick writes it.
	h.clock.Advance(time.Minute)
	h.tick()
	if got := h.store.persisted(t).Firing; len(got) != 1 || got[0].Key != "capacity:claude" {
		t.Fatalf("stored firing after the retry = %+v", got)
	}
	h.requireMessages(1)
	h.assertClean()
}

func TestServiceUnreadableStateAdoptsSilently(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt func(*memStore)
	}{
		{"corrupt JSON", func(m *memStore) { m.state = []byte("{not json") }},
		{"corrupt detector state", func(m *memStore) {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(m.state, &raw); err != nil {
				t.Fatalf("decode the saved state: %v", err)
			}
			raw["detectors"] = json.RawMessage(`{"down":"oops","fallback":[1]}`)
			m.state, _ = json.Marshal(raw)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
			h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)))
			h.tick()
			h.requireFiring("capacity:claude=critical")

			h.store.mu.Lock()
			tc.corrupt(h.store)
			h.store.mu.Unlock()
			h.svc = h.newService()
			h.clock.Advance(time.Minute)
			h.tick()
			// Conditions that are already true are adopted or kept, never
			// announced again.
			h.requireMessages(0)
			h.requireFiring("capacity:claude=critical")
			h.assertClean()
		})
	}
}

// pendingCapacityAlert leaves a capacity:claude alert firing and pending: the
// pool empties on a tick whose send fails.
func (h *harness) pendingCapacityAlert() {
	h.t.Helper()
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.notifier.failNext = 1
	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	h.tick()
	h.requireMessages(0)
	h.requireFiring("capacity:claude=critical")
	if got := h.svc.Status().PendingCount; got != 1 {
		h.t.Fatalf("pending = %d, want 1", got)
	}
}

func TestServiceStateLoadFailureIsRetriedBeforeWriting(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()
	setLoadErr := func(err error) {
		h.store.mu.Lock()
		h.store.loadStateErr = err
		h.store.mu.Unlock()
	}
	saves := func() int {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		return h.store.stateSaves
	}
	before := saves()

	// A process that starts while the store cannot be read neither
	// evaluates nor writes, also when it is stopped.
	setLoadErr(errors.New("database is locked"))
	stopped := h.newService()
	if err := stopped.StopAndWait(context.Background()); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	if err := h.svc.Tick(context.Background()); err == nil || !strings.Contains(err.Error(), "loading the alert state") {
		t.Fatalf("Tick with an unreadable store = %v, want a load error", err)
	}
	if got := saves(); got != before {
		t.Fatalf("the state was written %d time(s) before it was read", got-before)
	}
	if state := h.store.persisted(t); len(state.Pending) != 1 || len(state.Firing) != 1 {
		t.Fatalf("saved state after the failed read = %+v", state)
	}

	// The next round reads it: the saved queue is delivered and nothing is
	// announced again.
	setLoadErr(nil)
	h.clock.Advance(time.Minute)
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "0 of 2") {
		t.Fatalf("delivered message = %q", msgs[0])
	}
	h.requireFiring("capacity:claude=critical")
	h.assertClean()
}

func TestServiceDeliverySavedBeforeNextSend(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
		subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
	h.tick()

	// Two alerts in one round: when the second send starts, the first
	// delivery is already saved, so a crash repeats at most one message.
	var pendingAtSecondSend = -1
	h.notifier.onSend = func() {
		if h.notifier.attempts == 1 {
			pendingAtSecondSend = len(h.store.persisted(t).Pending)
		}
	}
	h.clock.Advance(time.Minute)
	retry := serviceT0.Add(time.Hour)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry),
		blockedCred(ProviderCodex, "x", retry), blockedCred(ProviderCodex, "y", retry))
	h.tick()
	h.requireMessages(2)
	if pendingAtSecondSend != 1 {
		t.Fatalf("saved pending entries at the second send = %d, want 1", pendingAtSecondSend)
	}
	h.assertClean()
}

func TestServiceSettingsSaveStopsSendRound(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
		subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
	h.tick()

	// The operator moves alerts to another chat while the first of two
	// messages is being sent: the second goes out with the new settings.
	var chats []string
	h.svc.newNotifier = func(settings appmodel.AlertSettings) Notifier {
		chats = append(chats, settings.ChatID)
		return h.notifier
	}
	saved := false
	h.notifier.onSend = func() {
		if saved {
			return
		}
		saved = true
		view, err := h.svc.Settings(context.Background())
		if err != nil {
			t.Errorf("Settings: %v", err)
			return
		}
		if _, err := h.svc.SaveSettings(context.Background(), SettingsInput{
			Enabled: true, ChatID: "-100777", Revision: int64Ptr(view.Revision),
		}); err != nil {
			t.Errorf("SaveSettings: %v", err)
		}
	}
	h.clock.Advance(time.Minute)
	retry := serviceT0.Add(time.Hour)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry),
		blockedCred(ProviderCodex, "x", retry), blockedCred(ProviderCodex, "y", retry))
	h.tick()
	h.requireMessages(1)
	if got := h.svc.Status().PendingCount; got != 1 {
		t.Fatalf("pending after the save = %d, want 1", got)
	}

	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(2)
	if strings.Join(chats, ",") != testChatID+",-100777" {
		t.Fatalf("send rounds used chats %v", chats)
	}
	h.assertClean()
}

func TestServiceSendRoundStopsAtAChangeDuringItsConnectionLookup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(h *harness)
	}{
		{"settings save", func(h *harness) {
			view, err := h.svc.Settings(context.Background())
			if err == nil {
				_, err = h.svc.SaveSettings(context.Background(), SettingsInput{
					Enabled: true, ChatID: "-100777", Revision: int64Ptr(view.Revision),
				})
			}
			if err != nil {
				h.t.Errorf("SaveSettings: %v", err)
			}
		}},
		{"retry_after hold", func(h *harness) {
			h.svc.holdSends(h.clock.Now(), &TelegramError{StatusCode: http.StatusTooManyRequests,
				Reason: TelegramErrorStatus, RetryAfter: time.Hour}, enabledAlertSettings())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
			h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
				subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
			h.tick()

			// The change comes while the round resolves the CPA connection
			// before its second message, the same CPA as before: the second
			// message is not sent to the old chat.
			h.notifier.onSend = func() {
				if h.notifier.attempts == 0 {
					h.resolver.mu.Lock()
					h.resolver.onResolve = func() { tc.change(h) }
					h.resolver.mu.Unlock()
				}
			}
			h.clock.Advance(time.Minute)
			retry := serviceT0.Add(time.Hour)
			h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry),
				blockedCred(ProviderCodex, "x", retry), blockedCred(ProviderCodex, "y", retry))
			h.tick()
			h.requireMessages(1)
			if got := h.svc.Status().PendingCount; got != 1 {
				t.Fatalf("pending after the round = %d, want 1", got)
			}
			h.assertClean()
		})
	}
}

func TestServiceQuickDisableEnableAdoptsSilently(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// Alerts are turned off and on again between two rounds, while the pool
	// recovers: the queued "0 of 2" must not go out.
	ctx := context.Background()
	view, err := h.svc.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings: %v", err)
	}
	off, err := h.svc.SaveSettings(ctx, SettingsInput{Enabled: false, ChatID: testChatID, Revision: int64Ptr(view.Revision)})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := h.svc.SaveSettings(ctx, SettingsInput{Enabled: true, ChatID: testChatID, Revision: int64Ptr(off.Revision)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingAlertsDisabledError {
		t.Fatalf("status after re-enabling = %+v", status)
	}
	h.assertClean()
}

func TestServiceKindOffDropsItsPendingAlerts(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Capacity = false })
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingKindDisabledError {
		t.Fatalf("status after turning the kind off = %+v", status)
	}
	h.assertClean()
}

// saveSettings saves in over the stored revision.
func (h *harness) saveSettings(in SettingsInput) {
	h.t.Helper()
	view, err := h.svc.Settings(context.Background())
	if err != nil {
		h.t.Fatalf("Settings: %v", err)
	}
	in.Revision = int64Ptr(view.Revision)
	if _, err := h.svc.SaveSettings(context.Background(), in); err != nil {
		h.t.Fatalf("SaveSettings: %v", err)
	}
}

func TestServiceDisableEnableSurvivesRestart(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// Alerts are turned off and on again, and the process restarts before
	// any round ran: the queued "0 of 2" must not go out after the restart.
	h.saveSettings(SettingsInput{Enabled: false, ChatID: testChatID, Language: LanguageEN})
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, Kinds: &KindTogglesInput{Forecast: boolPtr(false)}})
	h.svc = h.newService()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingAlertsDisabledError {
		t.Fatalf("status after the restart = %+v", status)
	}
	h.assertClean()
}

func TestServiceDisableEnableSurvivesFailedStateWrites(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// Alerts are turned off and on again while the state cannot be written,
	// and the process restarts before any write succeeds: the queued
	// "0 of 2" must not go out after the restart.
	h.store.mu.Lock()
	h.store.failSaves = 2
	h.store.mu.Unlock()
	h.saveSettings(SettingsInput{Enabled: false, ChatID: testChatID, Language: LanguageEN})
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, Kinds: &KindTogglesInput{Forecast: boolPtr(false)}})
	if state := h.store.persisted(t); len(state.Pending) != 1 {
		t.Fatalf("saved state after the failed writes = %+v", state)
	}
	h.requireRestartDropsQueue()
}

func TestServiceDisableEnableBeforeStateReadSurvivesRestart(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// The process starts while the state cannot be read, alerts are turned
	// off and on again, and it restarts before the read succeeded.
	h.store.mu.Lock()
	h.store.loadStateErr = errors.New("database is locked")
	h.store.mu.Unlock()
	h.svc = h.newService()
	h.saveSettings(SettingsInput{Enabled: false, ChatID: testChatID, Language: LanguageEN})
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, Kinds: &KindTogglesInput{Forecast: boolPtr(false)}})
	h.store.mu.Lock()
	h.store.loadStateErr = nil
	h.store.mu.Unlock()
	h.requireRestartDropsQueue()
}

// requireRestartDropsQueue restarts the service over a saved state that
// missed a settings save, while the pool recovers: the queue is dropped and
// the pool adopted silently.
func (h *harness) requireRestartDropsQueue() {
	h.t.Helper()
	h.svc = h.newService()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingSettingsUnsavedError {
		h.t.Fatalf("status after the restart = %+v", status)
	}
	h.assertClean()
}

func TestServiceSettingsSaveKeepsQueueAcrossRestart(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// A save that turns nothing off and reaches the saved state keeps the
	// queue across a restart.
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, Kinds: &KindTogglesInput{Forecast: boolPtr(false)}})
	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "0 of 2") {
		t.Fatalf("delivered message = %q", msgs[0])
	}
	h.requireFiring("capacity:claude=critical")
	h.assertClean()
}

func TestServiceDisableDuringSendKeepsTheDelivery(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// Alerts are turned off while the queued alert is being sent, and
	// Telegram accepts it: the chat has it, so history shows it delivered.
	turnedOff := false
	h.notifier.onSend = func() {
		if turnedOff {
			return
		}
		turnedOff = true
		h.saveSettings(SettingsInput{Enabled: false, ChatID: testChatID, Language: LanguageEN})
	}
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(1)
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || !status.History[0].Sent || status.History[0].SendError != "" {
		t.Fatalf("status after the delivery = %+v", status)
	}
	if state := h.store.persisted(t); len(state.Pending) != 0 || len(state.History) != 1 || !state.History[0].Sent {
		t.Fatalf("saved state after the delivery = %+v", state)
	}
	h.assertClean()
}

func TestServiceFallbackQuietWindowChangeAppliesAtOnce(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick() // adopts and loads the routing profiles
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1))
	h.tick()
	h.requireMessages(1)

	// The quiet window is cut from 15 to 2 minutes: a request 3 minutes
	// later opens a new episode, before any round ran with the new window.
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, FallbackQuietMinutes: intPtr(2)})
	h.clock.Advance(3 * time.Minute)
	if !h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1)) {
		t.Fatal("a request after the new quiet window joined the old episode")
	}
	h.tick()
	h.requireMessages(3)
	h.requireFiring("fallback:claude=warning")
	h.assertClean()
}

func TestServiceTestSendKeepsAnotherChatsHold(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	oldChat := enabledAlertSettings()
	newChat := enabledAlertSettings()
	newChat.ChatID = "-100777"
	held := func(settings appmodel.AlertSettings, at time.Time) bool {
		return h.svc.held(at, settings)
	}

	// A delivery to a new chat got an hour-long retry_after while a test to
	// the old chat was in flight: the test's success does not end that wait.
	until := h.clock.Now().Add(time.Hour)
	h.svc.holdsMu.Lock()
	h.svc.holds = sendHolds{targetOf(newChat): {until: until, settledAt: h.clock.Now()}}
	h.svc.holdsMu.Unlock()
	if err := h.svc.SendTest(ctx); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if !held(newChat, h.clock.Now()) {
		t.Fatal("a test to another chat ended the new chat's hold")
	}

	// Nor does a retry_after the test to the old chat gets: it holds the
	// old chat only.
	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier {
		return notifierFunc(func(context.Context, Message) error {
			return &TelegramError{StatusCode: http.StatusTooManyRequests, Reason: TelegramErrorStatus,
				Description: "Too Many Requests: retry after 120", RetryAfter: 2 * time.Minute}
		})
	}
	var sendErr *SendError
	if err := h.svc.SendTest(ctx); !errors.As(err, &sendErr) {
		t.Fatalf("SendTest = %v, want a *SendError", err)
	}
	later := h.clock.Now().Add(30 * time.Minute)
	if !held(newChat, later) {
		t.Fatal("a retry_after of the old chat replaced the new chat's hold")
	}
	if !held(oldChat, h.clock.Now()) || held(oldChat, h.clock.Now().Add(2*time.Minute)) {
		t.Fatal("the old chat's retry_after was not held for its two minutes")
	}

	// A test to the held chat ends its wait.
	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier { return h.notifier }
	h.store.update(func(s *appmodel.AlertSettings) { s.ChatID = newChat.ChatID })
	if err := h.svc.SendTest(ctx); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if held(newChat, h.clock.Now()) {
		t.Fatal("a test to the held chat did not end its hold")
	}
	h.assertClean()
}

func TestServiceSendRoundStopsAtANewRetryAfter(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
		subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
	h.tick()

	// While the first of two alerts is in flight, a test to the same chat
	// gets an hour-long retry_after: the round does not send the second.
	h.notifier.onSend = func() {
		if h.notifier.attempts == 0 {
			h.svc.holdSends(h.clock.Now(), &TelegramError{StatusCode: http.StatusTooManyRequests,
				Reason: TelegramErrorStatus, RetryAfter: time.Hour}, enabledAlertSettings())
		}
	}
	h.clock.Advance(time.Minute)
	retry := serviceT0.Add(time.Hour)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry),
		blockedCred(ProviderCodex, "x", retry), blockedCred(ProviderCodex, "y", retry))
	h.tick()
	h.requireMessages(1)
	if got := h.svc.Status().PendingCount; got != 1 {
		t.Fatalf("pending after the round = %d, want 1", got)
	}
	h.assertClean()
}

func TestServiceSendRoundSeesAHoldSetDuringItsStateWrite(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
		subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
	h.tick()

	// While the round saves the ack of the first of two alerts, a test to
	// the same chat gets an hour-long retry_after. Its hold does not wait for
	// that write, and the round does not send the second alert.
	settings := enabledAlertSettings()
	testDone := make(chan error, 1)
	var once sync.Once
	h.store.mu.Lock()
	h.store.onSaveState = func() {
		if len(h.notifier.texts()) != 1 {
			return
		}
		once.Do(func() {
			h.svc.newNotifier = func(appmodel.AlertSettings) Notifier {
				return notifierFunc(func(context.Context, Message) error {
					return &TelegramError{StatusCode: http.StatusTooManyRequests, Reason: TelegramErrorStatus,
						Description: "Too Many Requests: retry after 3600", RetryAfter: time.Hour}
				})
			}
			go func() { testDone <- h.svc.SendTest(context.Background()) }()
			deadline := time.Now().Add(failsafe)
			for !h.svc.held(h.clock.Now(), settings) {
				if time.Now().After(deadline) {
					t.Error("the test send's hold waited for the round's state write")
					return
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
	h.store.mu.Unlock()

	h.clock.Advance(time.Minute)
	retry := serviceT0.Add(time.Hour)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry),
		blockedCred(ProviderCodex, "x", retry), blockedCred(ProviderCodex, "y", retry))
	h.tick()
	select {
	case err := <-testDone:
		var sendErr *SendError
		if !errors.As(err, &sendErr) {
			t.Fatalf("SendTest = %v, want a *SendError", err)
		}
	case <-time.After(failsafe):
		t.Fatal("the test send did not finish")
	}
	h.requireMessages(1)
	if got := h.svc.Status().PendingCount; got != 1 {
		t.Fatalf("pending after the round = %d, want 1", got)
	}
	h.assertClean()
}

func TestServiceDeliveryHoldDoesNotOutliveALaterTestSuccess(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()
	settings := enabledAlertSettings()

	// The delivery gets an hour-long retry_after while a settings write
	// holds stateMu. A test to the same chat succeeds after it: the older
	// delivery result, applied once the write is done, must not hold the
	// chat again.
	testDone := make(chan error, 1)
	writeDone := make(chan struct{})
	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier {
		return notifierFunc(func(context.Context, Message) error {
			h.svc.stateMu.Lock() // the settings write
			h.svc.newNotifier = func(appmodel.AlertSettings) Notifier { return h.notifier }
			go func() {
				defer close(writeDone)
				defer h.svc.stateMu.Unlock()
				waitUntil(t, "the delivery's hold waited for stateMu", func() bool { return h.svc.held(h.clock.Now(), settings) })
				go func() { testDone <- h.svc.SendTest(context.Background()) }()
				waitUntil(t, "the test's success did not end the hold", func() bool { return !h.svc.held(h.clock.Now(), settings) })
			}()
			return &TelegramError{StatusCode: http.StatusTooManyRequests, Reason: TelegramErrorStatus,
				Description: "Too Many Requests: retry after 3600", RetryAfter: time.Hour}
		})
	}
	h.clock.Advance(time.Minute)
	h.tick()
	<-writeDone
	select {
	case err := <-testDone:
		if err != nil {
			t.Fatalf("SendTest: %v", err)
		}
	case <-time.After(failsafe):
		t.Fatal("the test send did not finish")
	}
	if h.svc.held(h.clock.Now(), settings) {
		t.Fatal("the older delivery result held the chat again after the test's success")
	}
	h.assertClean()
}

// waitUntil polls cond until it holds, failing the test (without stopping
// it) once failsafe has passed.
func waitUntil(t *testing.T, failure string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for !cond() {
		if time.Now().After(deadline) {
			t.Error(failure)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSendHoldsKeepTelegramsOrder(t *testing.T) {
	target := targetOf(enabledAlertSettings())
	var holds sendHolds
	received := serviceT0
	// A success that came back later is applied first: the older
	// retry_after applied after it is ignored.
	holds.settle(received.Add(time.Second), target, time.Time{})
	holds.settle(received, target, received.Add(time.Hour))
	if holds.holds(received.Add(time.Minute), enabledAlertSettings()) {
		t.Fatal("an older retry_after overrode a later success")
	}
	// A newer retry_after stands.
	holds.settle(received.Add(2*time.Second), target, received.Add(time.Hour))
	if !holds.holds(received.Add(time.Minute), enabledAlertSettings()) {
		t.Fatal("a newer retry_after was ignored")
	}
}

func TestSendHoldsKeepASuccessWhileAnOlderResultCanArrive(t *testing.T) {
	chatA := enabledAlertSettings()
	chatB := enabledAlertSettings()
	chatB.ChatID = "another-chat"
	var holds sendHolds
	received := serviceT0
	// A test to chat A succeeds; a result for chat B settles after it.
	holds.settle(received.Add(10*time.Second), targetOf(chatA), time.Time{})
	holds.settle(received.Add(20*time.Second), targetOf(chatB), received.Add(time.Hour))
	// A's earlier 429, applied late, holds nothing.
	holds.settle(received, targetOf(chatA), received.Add(time.Hour))
	if holds.holds(received.Add(30*time.Second), chatA) {
		t.Fatal("an older retry_after held chat A again after a result for chat B")
	}
	// Once no older result can arrive, the success is forgotten.
	holds.settle(received.Add(time.Hour), targetOf(chatB), time.Time{})
	if _, ok := holds[targetOf(chatA)]; ok {
		t.Fatalf("chat A's success is still kept an hour later: %+v", holds)
	}
}

func TestServiceQuickKindOffOnDropsItsQueue(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// The capacity kind is turned off and on again before any round saw it
	// off, while the pool recovers: its queued "0 of 2" must not go out, and
	// the recovered pool is adopted silently.
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN,
		Kinds: &KindTogglesInput{Capacity: boolPtr(false), Forecast: boolPtr(false)}})
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, Kinds: &KindTogglesInput{Forecast: boolPtr(false)}})
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingKindDisabledError {
		t.Fatalf("status after the kind went off and on = %+v", status)
	}
	h.assertClean()
}

func TestServiceSettingsSavedDuringPollAreNotOverruled(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// One of two subscriptions is blocked, which is a warning at the default
	// threshold of 1. The operator lowers the threshold to 0 while CPA is
	// answering the poll: the round must not queue the warning.
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), subscriptionCred(ProviderClaude, "b"))
	var once sync.Once
	h.cpa.mu.Lock()
	h.cpa.onCredentials = func() {
		once.Do(func() {
			h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN,
				CapacityThreshold: intPtr(0), Kinds: &KindTogglesInput{Forecast: boolPtr(false)}})
		})
	}
	h.cpa.mu.Unlock()
	h.clock.Advance(time.Minute)
	h.tick()
	if status := h.svc.Status(); status.PendingCount != 0 || len(status.History) != 0 {
		t.Fatalf("the round queued under the old threshold: %+v", status)
	}

	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	h.assertClean()
}

func TestServiceStateRetryKeepsEventsObservedMeanwhile(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.svc.observeEvents(failureEvents("a", serviceT0, http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusServiceUnavailable))
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(1)
	h.requireFiring("down:claude:a=critical")

	// The process restarts while the store cannot be read, and the
	// credential answers again before the read succeeds. The collector never
	// sends that success again, so it must survive the late read.
	h.store.mu.Lock()
	h.store.loadStateErr = errors.New("database is locked")
	h.store.mu.Unlock()
	h.svc = h.newService()
	h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusOK))
	if err := h.svc.Tick(context.Background()); err == nil {
		t.Fatalf("Tick with an unreadable store succeeded")
	}
	h.store.mu.Lock()
	h.store.loadStateErr = nil
	h.store.mu.Unlock()
	h.clock.Advance(time.Minute)
	h.tick()
	msgs := h.requireMessages(2)
	if !strings.Contains(msgs[1], "Label a") {
		t.Fatalf("recovery message = %q", msgs[1])
	}
	h.requireFiring()
	h.assertClean()
}

func TestServiceStopReadsTheStateTheRoundsCouldNotRead(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.svc.observeEvents(failureEvents("a", serviceT0, http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusServiceUnavailable))
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(1)
	h.requireFiring("down:claude:a=critical")

	// The process restarts while the store cannot be read, and the
	// credential answers again. The store recovers after the last round,
	// before the stop: the stop reads the state and saves the success.
	h.restartUnreadable()
	h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusOK))
	if err := h.svc.Tick(ctx); err == nil {
		t.Fatal("Tick with an unreadable store succeeded")
	}
	h.store.mu.Lock()
	h.store.loadStateErr = nil
	h.store.mu.Unlock()
	if err := h.svc.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}

	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	h.tick()
	msgs := h.requireMessages(2)
	if !strings.Contains(msgs[1], "Label a") {
		t.Fatalf("recovery message = %q", msgs[1])
	}
	h.requireFiring()
	h.assertClean()
}

func TestServiceStopDoesNotWaitPastItsDeadlineForASettingsSave(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	saved := h.store.persisted(t)

	// A settings save holds settingsMu, stuck on the store, when a process
	// whose state was never read stops: the stop gives up the late read at
	// its deadline, writes nothing and reports that the kept events were
	// not saved.
	h.restartUnreadable()
	h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusOK))
	h.store.mu.Lock()
	h.store.loadStateErr = nil
	h.store.mu.Unlock()
	h.svc.settingsMu.Lock()
	defer h.svc.settingsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- h.svc.StopAndWait(ctx) }()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("StopAndWait error = %v, want the deadline", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StopAndWait waited past its deadline for the settings save")
	}
	if got := h.store.persisted(t); !reflect.DeepEqual(got, saved) {
		t.Fatalf("the stop wrote a state it did not read: %+v", got)
	}
}

func TestServiceStopReportsAStateItStillCannotRead(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	saved := h.store.persisted(t)

	// The store stays unreadable through the stop: the events kept since
	// the start cannot be saved, and the stop says so.
	h.restartUnreadable()
	h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusOK))
	err := h.svc.StopAndWait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("StopAndWait error = %v, want the failed state read", err)
	}
	if got := h.store.persisted(t); !reflect.DeepEqual(got, saved) {
		t.Fatalf("the stop wrote a state it did not read: %+v", got)
	}
	h.assertClean()
}

// restartUnreadable restarts the service while the store cannot be read.
func (h *harness) restartUnreadable() {
	h.t.Helper()
	h.store.mu.Lock()
	h.store.loadStateErr = errors.New("database is locked")
	h.store.mu.Unlock()
	h.svc = h.newService()
}

// readableAgain lets the store be read: the first tick fails on the read, the
// next one, d later, reads the state.
func (h *harness) readableAgain(d time.Duration) {
	h.t.Helper()
	if err := h.svc.Tick(context.Background()); err == nil {
		h.t.Fatal("Tick with an unreadable store succeeded")
	}
	h.store.mu.Lock()
	h.store.loadStateErr = nil
	h.store.mu.Unlock()
	h.clock.Advance(d)
	h.tick()
}

func TestServiceStateRetryCountsFailuresAfterTheSavedEvent(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	saved := h.clock.Now()
	h.svc.observeEvents(failureEvents("a", saved, http.StatusOK))
	h.tick()

	// Before the late read: a failure older than the saved success, one
	// after it, and a long run of later failures. Only the stale one is left
	// out, so the run starts a minute after the saved success.
	h.restartUnreadable()
	h.clock.Advance(time.Minute)
	h.svc.observeEvents(failureEvents("a", saved.Add(-time.Minute), http.StatusServiceUnavailable))
	h.svc.observeEvents(failureEvents("a", saved.Add(time.Minute), http.StatusServiceUnavailable))
	h.clock.Advance(8 * time.Minute)
	run := make([]int, 40)
	for i := range run {
		run[i] = http.StatusServiceUnavailable
	}
	burst := failureEvents("a", h.clock.Now(), run...)
	for i := range burst {
		burst[i].TimestampMS = h.clock.Now().UnixMilli()
	}
	h.svc.observeEvents(burst)
	h.readableAgain(time.Minute)

	h.requireMessages(1)
	h.requireFiring("down:claude:a=critical")
	firing := h.svc.Status().Firing[0].Data
	if firing.FirstFailureAtMS != saved.Add(time.Minute).UnixMilli() || firing.FailureCount != 41 {
		t.Fatalf("down data = %+v, want 41 failures from a minute after the saved success", firing)
	}
	h.assertClean()
}

func TestServiceStateRetryContinuesTheSavedFallbackEpisode(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	claudeOnCodex := func(at time.Time) []usage.Event {
		return []usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "codex-sub",
			RequestedModel: "claude-opus-4-1", TimestampMS: at.UnixMilli()}}
	}
	saved := h.clock.Now()
	h.svc.observeEvents(claudeOnCodex(saved))
	h.tick()
	h.requireMessages(1)

	// Before the late read, a request from before the saved one comes in a
	// minute later, then a live one six minutes after the saved one: both
	// are within the quiet window of the saved episode, which goes on.
	h.restartUnreadable()
	h.clock.Advance(time.Minute)
	h.svc.observeEvents(claudeOnCodex(saved.Add(-10 * time.Minute)))
	h.clock.Advance(5 * time.Minute)
	h.svc.observeEvents(claudeOnCodex(h.clock.Now()))
	h.readableAgain(time.Minute)
	h.requireMessages(1)
	h.requireFiring("fallback:claude=warning")

	// It ends once quiet, with all three requests.
	h.clock.Advance(15 * time.Minute)
	h.tick()
	msgs := h.requireMessages(2)
	if !strings.Contains(msgs[1], "3 requests") {
		t.Fatalf("end message = %q, want 3 requests", msgs[1])
	}
	h.requireFiring()
	h.assertClean()
}

func TestServiceStateRetryReplaysWithTheQuietWindowOfItsTime(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	claudeOnCodex := func(at time.Time) []usage.Event {
		return []usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "codex-sub",
			RequestedModel: "claude-opus-4-1", TimestampMS: at.UnixMilli()}}
	}
	h.svc.observeEvents(claudeOnCodex(h.clock.Now()))
	h.tick()
	h.requireMessages(1)

	// Before the late read, a request three minutes after the saved one comes
	// in under the 15-minute window, which is then cut to 2 minutes. The
	// request joined the saved episode when it came in: nothing ends or opens.
	h.restartUnreadable()
	h.clock.Advance(3 * time.Minute)
	h.svc.observeEvents(claudeOnCodex(h.clock.Now()))
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, FallbackQuietMinutes: intPtr(2)})
	h.readableAgain(time.Minute)
	h.requireMessages(1)
	h.requireFiring("fallback:claude=warning")
	h.assertClean()
}

func TestServiceStateRetryAfterASettingsReadFailureKeepsTheQuietWindow(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	claudeOnCodex := func(at time.Time) []usage.Event {
		return []usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "codex-sub",
			RequestedModel: "claude-opus-4-1", TimestampMS: at.UnixMilli()}}
	}
	h.svc.observeEvents(claudeOnCodex(h.clock.Now()))
	h.tick()
	h.requireMessages(1)

	// The process restarts while neither the settings nor the state can be
	// read. A round then reads the 15-minute window, though not the state.
	// A request three minutes after the saved one comes in under that
	// window, which is then cut to 2 minutes: the request joined the saved
	// episode when it came in, so nothing ends or opens.
	h.store.mu.Lock()
	h.store.loadSettingsErr = errors.New("database is locked")
	h.store.mu.Unlock()
	h.restartUnreadable()
	h.store.mu.Lock()
	h.store.loadSettingsErr = nil
	h.store.mu.Unlock()
	if err := h.svc.Tick(context.Background()); err == nil {
		t.Fatal("Tick with an unreadable state succeeded")
	}
	h.clock.Advance(3 * time.Minute)
	h.svc.observeEvents(claudeOnCodex(h.clock.Now()))
	h.saveSettings(SettingsInput{Enabled: true, ChatID: testChatID, Language: LanguageEN, FallbackQuietMinutes: intPtr(2)})
	h.readableAgain(time.Minute)
	h.requireMessages(1)
	h.requireFiring("fallback:claude=warning")
	h.assertClean()
}

func TestServiceStateRetryReadsWithoutLocks(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.store.mu.Lock()
	h.store.loadStateErr = errors.New("database is locked")
	h.store.mu.Unlock()
	h.svc = h.newService()

	// The retried read hangs: event intake and Status must not wait for it.
	entered := make(chan struct{})
	release := make(chan struct{})
	h.store.mu.Lock()
	h.store.loadStateErr = nil
	h.store.onLoadState = func() {
		close(entered)
		<-release
	}
	h.store.mu.Unlock()
	tickDone := make(chan error, 1)
	go func() { tickDone <- h.svc.Tick(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(failsafe):
		t.Fatal("the tick never retried the state read")
	}

	intakeDone := make(chan struct{})
	go func() {
		h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusOK))
		_ = h.svc.Status()
		close(intakeDone)
	}()
	select {
	case <-intakeDone:
	case <-time.After(failsafe):
		t.Fatal("event intake or Status waited for the state read")
	}
	close(release)
	select {
	case err := <-tickDone:
		if err != nil {
			t.Fatalf("Tick: %v", err)
		}
	case <-time.After(failsafe):
		t.Fatal("the tick did not finish")
	}
}

func TestServiceFallbackReplacedEpisodeKeepsFinalCount(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick() // adopts and loads the routing profiles

	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1))
	h.tick()
	h.requireMessages(1)

	// Two more requests join the episode, it goes quiet and a new one opens,
	// all before the next round: the end message counts all three.
	h.clock.Advance(time.Minute)
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 2))
	h.clock.Advance(16 * time.Minute)
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1))
	h.tick()
	msgs := h.requireMessages(3)
	if !strings.Contains(msgs[1], "3 requests") {
		t.Fatalf("end message of the replaced episode = %q, want 3 requests", msgs[1])
	}
	h.requireFiring("fallback:claude=warning")
	h.assertClean()
}

func TestServiceRetryAfterHoldsOnlyItsBotAndChat(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier {
		return notifierFunc(func(context.Context, Message) error {
			return &TelegramError{StatusCode: http.StatusTooManyRequests, Reason: TelegramErrorStatus,
				Description: "Too Many Requests: retry after 3600", RetryAfter: time.Hour}
		})
	}
	h.clock.Advance(time.Minute)
	h.tick()

	// The operator moves alerts to another chat: the hour-long wait of the
	// old one does not hold the new chat's deliveries.
	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier { return h.notifier }
	h.store.update(func(s *appmodel.AlertSettings) { s.ChatID = "-100777" })
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(1)
	h.assertClean()
}

func TestServiceCPAChangeDropsPendingAlerts(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	other := newCPAStub(t)
	other.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.resolver.set(other.URL())
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingCPAChangedError {
		t.Fatalf("status after the CPA switch = %+v", status)
	}
	h.assertClean()
}

func TestServiceCPAChangeStopsTheSendRound(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"),
		subscriptionCred(ProviderCodex, "x"), subscriptionCred(ProviderCodex, "y"))
	h.tick()

	// The operator switches to another CPA while the first of two alerts
	// about the old one is being sent: the second is dropped, not sent.
	other := newCPAStub(t)
	other.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	switched := false
	h.notifier.onSend = func() {
		if !switched {
			switched = true
			h.resolver.set(other.URL())
		}
	}
	h.clock.Advance(time.Minute)
	retry := serviceT0.Add(time.Hour)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", retry), blockedCred(ProviderClaude, "b", retry),
		blockedCred(ProviderCodex, "x", retry), blockedCred(ProviderCodex, "y", retry))
	h.tick()
	h.requireMessages(1)
	if got := h.svc.Status().PendingCount; got != 1 {
		t.Fatalf("pending after the switch = %d, want 1", got)
	}

	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(1)
	status := h.svc.Status()
	if status.PendingCount != 0 || status.History[0].SendError != PendingCPAChangedError {
		t.Fatalf("status after the switching round = %+v", status)
	}
	h.assertClean()
}

func TestServiceHoldsDeliveriesDuringTelegramRetryAfter(t *testing.T) {
	h := newHarness(t)
	h.pendingCapacityAlert()

	// Telegram asks for a wait longer than one send can take.
	var flood int
	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier {
		return notifierFunc(func(context.Context, Message) error {
			flood++
			return &TelegramError{StatusCode: http.StatusTooManyRequests, Reason: TelegramErrorStatus,
				Description: "Too Many Requests: retry after 300", RetryAfter: 5 * time.Minute}
		})
	}
	h.clock.Advance(time.Minute)
	h.tick()
	if flood != 1 {
		t.Fatalf("sends = %d, want 1", flood)
	}
	for i := 0; i < 4; i++ {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	if flood != 1 {
		t.Fatalf("sends during the retry_after = %d, want none", flood-1)
	}

	h.svc.newNotifier = func(appmodel.AlertSettings) Notifier { return h.notifier }
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(1)
	h.assertClean()
}

type notifierFunc func(context.Context, Message) error

func (f notifierFunc) Send(ctx context.Context, msg Message) error { return f(ctx, msg) }

func TestServiceRestoredPollingDoesNotCountPausedTime(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// The CPA connection is cleared for ten minutes, then restored to a CPA
	// that is down: the outage is timed from the first failed poll.
	h.resolver.mu.Lock()
	h.resolver.ok = false
	h.resolver.mu.Unlock()
	for i := 0; i < 10; i++ {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	h.cpa.setDown(true)
	h.resolver.set(h.cpa.URL())
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()

	for i := 0; i < 5; i++ {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	h.requireMessages(1)
	h.requireFiring("cpa_unreachable=critical")
	h.assertClean()
}

func TestAcceptance_KindToggleOffWhileFiring(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	h.tick()
	h.requireMessages(1)
	h.requireFiring("capacity:claude=critical")

	// Turning a firing kind off forgets it without a "resolved" message.
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Capacity = false })
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(1)
	h.requireFiring()
	h.assertClean()
}

func TestServiceRoutingPollFailureKeepsRouting(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick() // loads the routing profiles

	h.cpa.setRoutingDown(true)
	h.clock.Advance(time.Minute)
	h.tick()
	if got := h.svc.Status().LastPollError; !strings.HasPrefix(got, errRoutingPollPrefix) {
		t.Fatalf("last poll error = %q, want the routing prefix", got)
	}

	// The fallback detector keeps the routing of the last good poll.
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1))
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Claude API") {
		t.Fatalf("fallback message = %q", msgs[0])
	}

	h.cpa.setRoutingDown(false)
	h.clock.Advance(time.Minute)
	h.tick()
	if got := h.svc.Status().LastPollError; got != "" {
		t.Fatalf("last poll error after recovery = %q", got)
	}
	h.assertClean()
}

func TestServiceCPAUnreachableSurvivesRestart(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	h.cpa.setDown(true)
	for i := 0; i < 6; i++ {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	h.requireMessages(1)
	h.requireFiring("cpa_unreachable=critical")

	// The process restarts while CPA is still down. Its first failed polls
	// must not announce a recovery.
	h.svc = h.newService()
	for i := 0; i < 7; i++ {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	h.requireMessages(1)
	h.requireFiring("cpa_unreachable=critical")

	// Only a successful poll ends it.
	h.cpa.setDown(false)
	h.clock.Advance(time.Minute)
	h.tick()
	msgs := h.requireMessages(2)
	if !strings.Contains(msgs[1], "CPA is reachable again") {
		t.Fatalf("recovery message = %q", msgs[1])
	}
	h.requireFiring()
	h.assertClean()
}

func TestServiceReenableSupersedesPending(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Kinds.Forecast = false })
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// An alert fails to deliver, then alerts are turned off.
	h.notifier.failNext = 1
	h.clock.Advance(time.Minute)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	h.tick()
	h.requireMessages(0)
	h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = false })
	h.clock.Advance(time.Minute)
	h.tick()

	// The pool recovered while alerts were off. Turning them on again must
	// not deliver the stale "0 of 2" that no recovery would ever follow.
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = true })
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	status := h.svc.Status()
	if status.PendingCount != 0 || len(status.History) != 1 || status.History[0].SendError != PendingSupersededError {
		t.Fatalf("status after re-enabling = %+v", status)
	}
	h.assertClean()
}

func TestAcceptance_DBConfiguredConnection(t *testing.T) {
	captureLogs(t)
	cfg := testutil.NewConfig(t) // no CPA URL or management key in the environment
	db := testutil.NewStore(t, cfg)
	stub := newCPAStub(t)
	stub.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), subscriptionCred(ProviderClaude, "b"))
	ctx := context.Background()
	if err := db.SaveManagerConfig(ctx, store.ManagerConfig{CPAConnection: store.ManagerCPAConnectionConfig{
		CPABaseURL:    stub.URL(),
		ManagementKey: testManagementKey,
	}}); err != nil {
		t.Fatalf("save manager config: %v", err)
	}
	if err := db.Settings.SaveAlertSettings(ctx, enabledAlertSettings()); err != nil {
		t.Fatalf("save alert settings: %v", err)
	}
	// No collector runs: the connection comes from the resolver alone.
	resolver := managerconfig.New(config.Config{}, db, nil)
	clock := &fakeClock{now: serviceT0}
	notifier := &recordingNotifier{token: testBotToken}
	svc := newService(db.Settings, resolver, func(appmodel.AlertSettings) Notifier { return notifier }, clock.Now)
	svc.loc = time.UTC
	svc.restore()

	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	clock.Advance(time.Minute)
	stub.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), blockedCred(ProviderClaude, "b", serviceT0.Add(time.Hour)))
	if err := svc.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if got := notifier.texts(); len(got) != 1 {
		t.Fatalf("messages = %q, want one capacity alert", got)
	}
	status := svc.Status()
	if status.LastPollAtMS != clock.Now().UnixMilli() || status.LastPollError != "" {
		t.Fatalf("status poll = %d %q", status.LastPollAtMS, status.LastPollError)
	}
	raw, err := db.Settings.LoadAlertState(ctx)
	if err != nil || !strings.Contains(string(raw), `"capacity:claude"`) {
		t.Fatalf("persisted state = %s (%v)", raw, err)
	}
	encoded, _ := json.Marshal(status)
	assertNoSecrets(t, []string{string(encoded), string(raw)}, testBotToken, testManagementKey, testRawClientKey)
}

func TestAcceptance_BaseURLChangeClearsCaches(t *testing.T) {
	h := newHarness(t)
	reset := serviceT0.Add(6 * 24 * time.Hour)
	h.cpa.setCredentials(claudeWeeklyCred("a", 10, reset, serviceT0), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.svc.observeEvents(failureEvents("a", serviceT0, http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(1)
	h.requireFiring("down:claude:a=critical")
	if got := len(h.svc.forecaster.samples.Samples("a")); got != 2 {
		t.Fatalf("samples before the switch = %d, want 2", got)
	}

	other := newCPAStub(t)
	other.routing = map[string]any{"shared": map[string]any{"providers": map[string]any{}}}
	other.setCredentials(claudeWeeklyCred("a", 50, reset, serviceT0), subscriptionCred(ProviderClaude, "b"))
	h.resolver.set(other.URL())
	h.clock.Advance(time.Minute)
	h.tick()

	h.requireMessages(1) // the old CPA's alert neither resolves nor repeats
	h.requireFiring()
	if got := len(h.svc.forecaster.samples.Samples("a")); got != 1 {
		t.Fatalf("samples after the switch = %d, want 1", got)
	}
	h.svc.detectorMu.Lock()
	downState := h.svc.down.State()
	routing := h.svc.fallback.routing
	h.svc.detectorMu.Unlock()
	if len(downState.Credentials) != 0 {
		t.Fatalf("down state after the switch = %+v", downState)
	}
	if _, ok := routing.Shared.Providers[ProviderClaude]; ok {
		t.Fatalf("routing of the old CPA survived the switch: %+v", routing)
	}
	if got := h.svc.engine.CPABaseURL(); got != other.URL() {
		t.Fatalf("state base URL = %q, want %q", got, other.URL())
	}

	// The new CPA's conditions are live after the silent adoption.
	h.svc.observeEvents(fallbackEvents(h.clock.Now(), 1))
	h.tick()
	h.requireMessages(1) // no fallback routing on the new CPA
	h.assertClean()
}

// switchedCPA points the resolver at a new CPA with the same two Claude
// subscriptions and returns it.
func (h *harness) switchedCPA() *cpaStub {
	h.t.Helper()
	other := newCPAStub(h.t)
	other.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.resolver.set(other.URL())
	return other
}

func TestServiceCPAChangeKeepsTheNewCPAsEventsConsumedFirst(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// The collector switches to the new CPA before the round that resets the
	// detectors: the new CPA's failures of a survive the reset, a late batch
	// of the old CPA's failures of b does not.
	other := h.switchedCPA()
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{CPAUpstreamURL: h.cpa.URL()},
		failureEvents("b", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{CPAUpstreamURL: other.URL() + "/"},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)

	// a stays silent: its alert fires once the delay has passed.
	h.clock.Advance(10 * time.Minute)
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Label a") {
		t.Fatalf("down message = %q", msgs[0])
	}
	h.requireFiring("down:claude:a=critical")
	h.svc.detectorMu.Lock()
	kept := h.svc.otherCPA
	h.svc.detectorMu.Unlock()
	if kept != nil {
		t.Fatalf("events of another CPA are still kept after the switch: %+v", kept.events)
	}
	h.assertClean()
}

func TestServiceCPAChangeKeepsTheNewCPAsEventsAcrossTheStateRetry(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// The process restarts on a new CPA while the store cannot be read, and
	// the collector consumes three failures of a meanwhile. The late read
	// replays them into the old CPA's detectors, which the switch resets:
	// the failures must survive it.
	other := h.switchedCPA()
	h.restartUnreadable()
	h.svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{CPAUpstreamURL: other.URL()},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.readableAgain(time.Minute)
	h.requireMessages(0)

	h.clock.Advance(10 * time.Minute)
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Label a") {
		t.Fatalf("down message = %q", msgs[0])
	}
	h.requireFiring("down:claude:a=critical")
	h.assertClean()
}

func TestServiceCPAChangeKeepsALateBatchOfTheOldCPAOut(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	old := h.cpa.URL()
	other := h.switchedCPA()
	h.clock.Advance(time.Minute)
	h.tick() // switches to the new CPA

	// A late batch of the old CPA's fallback requests and failures reaches
	// neither the new CPA's detectors nor its alerts.
	late := append(fallbackEvents(h.clock.Now(), 1),
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway)...)
	if h.svc.observeEventsFrom(old, late) {
		t.Fatal("a late batch of the old CPA opened a fallback episode on the new one")
	}
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	h.svc.detectorMu.Lock()
	kept, downState := h.svc.otherCPA, h.svc.down.State()
	h.svc.detectorMu.Unlock()
	if kept != nil {
		t.Fatalf("the old CPA's late events are still kept: %+v", kept.events)
	}
	if len(downState.Credentials) != 0 {
		t.Fatalf("down state of the new CPA = %+v, want nothing of the old one", downState)
	}

	// The new CPA's own fallback is announced.
	if !h.svc.observeEventsFrom(other.URL(), fallbackEvents(h.clock.Now(), 1)) {
		t.Fatal("the new CPA's fallback request opened no episode")
	}
	h.tick()
	if msgs := h.requireMessages(1); !strings.Contains(msgs[0], "Claude API") {
		t.Fatalf("fallback message = %q", msgs[0])
	}
	h.assertClean()
}

func TestServiceCPAChangeKeepsTheNewCPAsEventsConsumedWhileARoundResolved(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// A round resolves the old CPA; before it records that, the collector
	// switches to the new CPA and consumes three failures of a. The round
	// keeps them for the next one, which switches.
	h.resolver.onResolve = func() {
		other := h.switchedCPA()
		h.svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{CPAUpstreamURL: other.URL()},
			failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	}
	h.clock.Advance(time.Minute)
	h.tick()
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)

	// a stays silent: its alert fires once the delay has passed.
	h.clock.Advance(10 * time.Minute)
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Label a") {
		t.Fatalf("down message = %q", msgs[0])
	}
	h.requireFiring("down:claude:a=critical")
	h.assertClean()
}

func TestServiceStateRetryKeepsAnotherCPAsEventsOutOfTheRestoredDetectors(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// While the store cannot be read, the collector consumes failures of a
	// from another CPA; the connection stays on the restored one.
	h.restartUnreadable()
	h.svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{CPAUpstreamURL: "http://another-cpa.invalid"},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.readableAgain(time.Minute)
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	h.svc.detectorMu.Lock()
	kept, downState := h.svc.otherCPA, h.svc.down.State()
	h.svc.detectorMu.Unlock()
	if kept != nil || downState.Credentials["a"].Failures != 0 {
		t.Fatalf("another CPA's failures reached the restored detectors: kept %+v, down %+v", kept, downState)
	}
	h.assertClean()
}

func TestServiceKeepsNoEventsAsAnotherCPAsBeforeAnyRound(t *testing.T) {
	h := newHarness(t)
	h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = false })
	h.svc = h.newService() // a fresh installation with alerts off
	h.tick()

	// Before any round resolved a connection, the detectors take the CPA of
	// the first events as theirs: its events are observed, not kept.
	h.svc.HandleUsageEvents(context.Background(), collector.RuntimeConfig{CPAUpstreamURL: h.cpa.URL()},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.svc.detectorMu.Lock()
	kept, downState := h.svc.otherCPA, h.svc.down.State()
	h.svc.detectorMu.Unlock()
	if kept != nil {
		t.Fatalf("events kept before any round: %+v", kept.events)
	}
	if downState.Credentials["a"].Failures != 3 {
		t.Fatalf("down state = %+v, want the three failures observed", downState)
	}
	h.assertClean()
}

func TestServiceFreshInstallKeepsTheFirstCPAsEventsFromAnother(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = false })
			h.svc = h.newService() // a fresh installation with alerts off
			h.tick()

			// While alerts are off, the collector consumes a fallback request
			// and three failures of a from the first CPA.
			events := append([]usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "x",
				RequestedModel: "claude-opus-4-1", TimestampMS: h.clock.Now().UnixMilli()}}, // opens a fallback episode without routing

				failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway)...)
			h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{CPAUpstreamURL: h.cpa.URL()}, events)
			if restart {
				if err := h.svc.StopAndWait(ctx); err != nil {
					t.Fatalf("StopAndWait: %v", err)
				}
				h.svc = h.newService()
			}

			// Alerts are turned on with another CPA connected: the first CPA's
			// episode and failures are not the new one's.
			h.switchedCPA()
			h.store.update(func(s *appmodel.AlertSettings) { s.Enabled = true })
			h.clock.Advance(time.Minute)
			h.tick()
			h.requireFiring()
			h.clock.Advance(30 * time.Minute)
			h.tick()
			h.requireMessages(0)
			h.requireFiring()
			h.assertClean()
		})
	}
}

func TestServiceSettingsSaveDuringACPASwitchSavesNoOldDetectorState(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.svc.observeEvents(failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	h.tick() // saves the old CPA's failures of a

	// A settings save during the switching round's poll writes the state;
	// the process crashes before that round evaluates.
	other := h.switchedCPA()
	other.mu.Lock()
	other.onCredentials = func() {
		other.onCredentials = nil
		view, err := h.svc.Settings(context.Background())
		if err == nil {
			_, err = h.svc.SaveSettings(context.Background(), SettingsInput{Enabled: true, ChatID: testChatID,
				Language: LanguageEN, Revision: int64Ptr(view.Revision)})
		}
		if err != nil {
			t.Errorf("SaveSettings during the poll: %v", err)
		}
	}
	other.mu.Unlock()
	h.clock.Advance(time.Minute)
	h.tick()
	state := h.store.persisted(t)
	var down DownState
	if err := json.Unmarshal(state.Detectors[downDetectorName], &down); err != nil {
		t.Fatalf("decode the saved down state: %v", err)
	}
	if state.CPABaseURL != other.URL() || len(down.Credentials) != 0 {
		t.Fatalf("saved state of %q holds down state %+v, want the new CPA's empty one", state.CPABaseURL, down)
	}

	// Restarted on the new CPA, a stays silent: the old CPA's failures raise
	// nothing.
	h.svc = h.newService()
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	h.assertClean()
}

func TestServiceStopKeepsTheNewCPAsEventsConsumedBeforeTheSwitch(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// The collector switches to the new CPA and consumes three failures of
	// a; the process stops before a round switches the alerts to it.
	other := h.switchedCPA()
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{CPAUpstreamURL: other.URL()},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	if err := h.svc.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireMessages(0)

	// a stays silent: its alert fires once the delay has passed.
	h.clock.Advance(10 * time.Minute)
	h.tick()
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "Label a") {
		t.Fatalf("down message = %q", msgs[0])
	}
	h.requireFiring("down:claude:a=critical")
	if _, ok := h.store.persisted(t).Detectors[otherCPAStateName]; ok {
		t.Fatal("the kept events are still saved after the switch replayed them")
	}
	h.assertClean()
}

func TestServiceRestoredEventsOfAnotherCPAAreDroppedByTheNextRound(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// A batch of another CPA is kept when the process stops; the restarted
	// process stays on the same CPA, so its first round drops it.
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{CPAUpstreamURL: "http://another-cpa.invalid"},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	if err := h.svc.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	h.tick()
	h.svc.detectorMu.Lock()
	kept, downState := h.svc.otherCPA, h.svc.down.State()
	h.svc.detectorMu.Unlock()
	if kept != nil || downState.Credentials["a"].Failures != 0 {
		t.Fatalf("another CPA's restored failures were not dropped: kept %+v, down %+v", kept, downState)
	}
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	h.assertClean()
}

func TestServiceSettingsSaveDuringAPollSavesNoDroppedEventsOfAnotherCPA(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.tick()

	// Failures of another CPA are kept when the process stops. The restarted
	// process stays on the same CPA, so its first round drops them; a
	// settings save during that round's poll writes the state, and the
	// process crashes before the round evaluates.
	other := newCPAStub(t)
	other.setCredentials(subscriptionCred(ProviderClaude, "a"), subscriptionCred(ProviderClaude, "b"))
	h.svc.HandleUsageEvents(ctx, collector.RuntimeConfig{CPAUpstreamURL: other.URL()},
		failureEvents("a", h.clock.Now(), http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway))
	if err := h.svc.StopAndWait(ctx); err != nil {
		t.Fatalf("StopAndWait: %v", err)
	}
	h.svc = h.newService()
	h.cpa.mu.Lock()
	h.cpa.onCredentials = func() {
		h.cpa.onCredentials = nil
		view, err := h.svc.Settings(ctx)
		if err == nil {
			_, err = h.svc.SaveSettings(ctx, SettingsInput{Enabled: true, ChatID: testChatID,
				Language: LanguageEN, Revision: int64Ptr(view.Revision)})
		}
		if err != nil {
			t.Errorf("SaveSettings during the poll: %v", err)
		}
	}
	h.cpa.mu.Unlock()
	h.clock.Advance(time.Minute)
	h.tick()
	if _, ok := h.store.persisted(t).Detectors[otherCPAStateName]; ok {
		t.Fatal("the save wrote back the kept events the round dropped")
	}

	// Restarted on the other CPA, a stays silent: the dropped failures are
	// not replayed.
	h.resolver.set(other.URL())
	h.svc = h.newService()
	h.clock.Advance(time.Minute)
	h.tick()
	h.clock.Advance(10 * time.Minute)
	h.tick()
	h.requireMessages(0)
	h.requireFiring()
	h.assertClean()
}

func TestServiceCPAChangeClearsTheOldCPAsFiringAlerts(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.requireFiring("capacity:claude=warning") // adopted
	history := h.historyTransitions()

	// The new CPA cannot be polled yet: the old CPA's alert leaves the
	// current alerts at once, without a transition.
	other := h.switchedCPA()
	other.server.Close()
	h.clock.Advance(time.Minute)
	h.tick()
	h.requireFiring()
	h.requireMessages(0)
	if got := h.historyTransitions(); strings.Join(got, ",") != strings.Join(history, ",") {
		t.Fatalf("history = %v, want it unchanged: %v", got, history)
	}
	if !h.svc.engine.AdoptionDue(KindCapacity) {
		t.Fatal("the new CPA's capacity is no longer adopted silently")
	}
	h.assertClean()
}

func TestServiceCancelledTestDoesNotHoldAfterALaterSuccess(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	settings := enabledAlertSettings()
	cancelledTest := func(age time.Duration) {
		t.Helper()
		h.svc.newNotifier = func(appmodel.AlertSettings) Notifier {
			return notifierFunc(func(context.Context, Message) error {
				return &TelegramError{StatusCode: http.StatusTooManyRequests, Reason: TelegramErrorCanceled,
					RetryAfter: 15 * time.Second, RetryAfterAge: age, cause: context.Canceled}
			})
		}
		var sendErr *SendError
		if err := h.svc.SendTest(ctx); !errors.As(err, &sendErr) {
			t.Fatalf("SendTest = %v, want a *SendError", err)
		}
	}

	// A test got a 30 s retry_after and waits it out; meanwhile another test
	// to the same chat succeeds.
	if err := h.svc.SendTest(ctx); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	// The first test is cancelled 15 s into its wait, 10 s after the
	// success: its 429 came before the success, so it holds nothing.
	h.clock.Advance(10 * time.Second)
	cancelledTest(15 * time.Second)
	if h.svc.held(h.clock.Now(), settings) {
		t.Fatal("a cancelled test's 429 that came before a later success held the deliveries")
	}

	// A 429 that came after the success holds them for what is left.
	cancelledTest(5 * time.Second)
	if !h.svc.held(h.clock.Now(), settings) || h.svc.held(h.clock.Now().Add(15*time.Second), settings) {
		t.Fatal("a 429 after the success was not held for the 15 s left")
	}
	h.assertClean()
}

// --- unit tests of the service helpers --------------------------------------

func TestServiceDisabledOrUnconfiguredDoesNothing(t *testing.T) {
	h := newHarness(t)
	h.resolver.mu.Lock()
	h.resolver.ok = false
	h.resolver.mu.Unlock()
	h.tick()
	if got := h.cpa.requestCount(); got != 0 {
		t.Fatalf("an unconfigured service polled CPA %d times", got)
	}
	if got := h.svc.Status().LastPollError; got != errCPANotConfigured {
		t.Fatalf("last poll error = %q", got)
	}
	h.assertClean()
}

func TestServiceCPAUnreachableSkipsPollKinds(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(blockedCred(ProviderClaude, "a", serviceT0.Add(time.Hour)), subscriptionCred(ProviderClaude, "b"))
	h.tick()
	h.requireFiring("capacity:claude=warning") // adopted

	h.cpa.server.Close()
	for i := 0; i < 5; i++ {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	// Capacity stays as it was while polls fail; cpa_unreachable fires at 5 min.
	h.requireFiring("capacity:claude=warning", "cpa_unreachable=critical")
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "CPA") {
		t.Fatalf("unreachable message = %q", msgs[0])
	}
	status := h.svc.Status()
	if status.LastPollError == "" || status.LastPollAtMS != serviceT0.UnixMilli() {
		t.Fatalf("status = %+v", status)
	}
	h.assertClean()
}

func TestServiceSendTest(t *testing.T) {
	h := newHarness(t)
	if err := h.svc.SendTest(context.Background()); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	msgs := h.requireMessages(1)
	if !strings.Contains(msgs[0], "test message") {
		t.Fatalf("test message = %q", msgs[0])
	}
	if !h.svc.Status().LastSend.OK {
		t.Fatalf("last send = %+v", h.svc.Status().LastSend)
	}

	h.notifier.failNext = 1
	err := h.svc.SendTest(context.Background())
	if err == nil {
		t.Fatal("SendTest succeeded with a failing notifier")
	}
	var sendErr *SendError
	if !errors.As(err, &sendErr) || sendErr.Message == "" {
		t.Fatalf("SendTest with a failing notifier = %T %v, want *SendError", err, err)
	}
	if last := h.svc.Status().LastSend; last.OK || last.Error == "" {
		t.Fatalf("last send after failure = %+v", last)
	}
	assertNoSecrets(t, []string{err.Error()}, testBotToken)

	h.store.update(func(s *appmodel.AlertSettings) { s.BotToken = "" })
	var settingsErr *SettingsError
	if err := h.svc.SendTest(context.Background()); !errors.As(err, &settingsErr) || settingsErr.Code != CodeBotTokenRequired {
		t.Fatalf("SendTest without a token = %v", err)
	}
	h.store.update(func(s *appmodel.AlertSettings) { s.BotToken = testBotToken; s.ChatID = "" })
	if err := h.svc.SendTest(context.Background()); !errors.As(err, &settingsErr) || settingsErr.Code != CodeChatIDRequired {
		t.Fatalf("SendTest without a chat id = %v", err)
	}
	h.assertClean()
}

func TestServiceStatusJSONFields(t *testing.T) {
	h := newHarness(t)
	raw, err := json.Marshal(h.svc.Status())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"firing", "history", "forecast", "pending_count", "last_poll_at_ms", "last_poll_error", "last_send"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("status JSON lacks %q: %s", key, raw)
		}
	}
	if len(fields) != 7 {
		t.Fatalf("status JSON has extra fields: %s", raw)
	}
	if string(fields["firing"]) != "[]" || string(fields["history"]) != "[]" {
		t.Fatalf("empty lists must encode as []: %s", raw)
	}
}

func TestServiceSettingsRoundTrip(t *testing.T) {
	h := newHarness(t)
	view, err := h.svc.Settings(context.Background())
	if err != nil || !view.Enabled || !view.BotTokenSet {
		t.Fatalf("Settings = %+v, %v", view, err)
	}
	saved, err := h.svc.SaveSettings(context.Background(), SettingsInput{Enabled: true, ChatID: testChatID, Revision: int64Ptr(view.Revision)})
	if err != nil || saved.Revision != view.Revision+1 || !saved.BotTokenSet {
		t.Fatalf("SaveSettings = %+v, %v", saved, err)
	}
	if _, err := h.svc.SaveSettings(context.Background(), SettingsInput{Revision: int64Ptr(view.Revision)}); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("stale save = %v", err)
	}
}

func TestSendErrorTextRedactsToken(t *testing.T) {
	text := sendErrorText(errors.New("dial https://api.telegram.org/bot"+testBotToken+"/sendMessage failed"), testBotToken)
	assertNoSecrets(t, []string{text}, testBotToken)
	if len([]rune(sendErrorText(errors.New(strings.Repeat("x", 1000)), ""))) > maxSendErrorRunes {
		t.Fatal("send error text is not bounded")
	}
}
