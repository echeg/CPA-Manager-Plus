package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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

// memStore is an in-memory Store. failSaves fails the next state saves and
// loadStateErr fails the state load.
type memStore struct {
	mu           sync.Mutex
	settings     appmodel.AlertSettings
	hasSettings  bool
	state        []byte
	stateSaves   int
	failSaves    int
	loadStateErr error
}

func (m *memStore) LoadAlertSettings(context.Context) (appmodel.AlertSettings, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	defer m.mu.Unlock()
	if m.loadStateErr != nil {
		return nil, m.loadStateErr
	}
	return append([]byte(nil), m.state...), nil
}

func (m *memStore) SaveAlertState(_ context.Context, data []byte) error {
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
}

func (r *staticResolver) ResolveSetup(context.Context) (appmodel.Setup, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.setup, r.ok, nil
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
// 503; routingDown answers the routing profiles with 500.
type cpaStub struct {
	server      *httptest.Server
	mu          sync.Mutex
	credentials []map[string]any
	routing     map[string]any
	requests    int
	down        bool
	routingDown bool
}

func newCPAStub(t *testing.T) *cpaStub {
	t.Helper()
	stub := &cpaStub{routing: defaultRouting()}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	h.store.failSaves = 2 // both writes of the next tick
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
		{"load failure", func(m *memStore) { m.loadStateErr = errors.New("database is locked") }},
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
