package alerting

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

var fallbackBase = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

const (
	fallbackClaudeCredential = "0094aaba11112222"
	fallbackCodexCredential  = "32b95b1533334444"
	// fallbackKeyedClientKey is a synthetic client key with its own profile.
	fallbackKeyedClientKey = "sk-test-keyed-client-0000000000000000000000000000000000000000000000"
)

func fallbackSettings() appmodel.AlertSettings {
	return appmodel.AlertSettings{FallbackQuietMinutes: 15}
}

// fallbackRouting is a shared profile with the Claude and Codex API-key
// fallbacks on, plus a key profile that runs Claude on the same credential
// in mode api with fallback off.
func fallbackRouting() RoutingState {
	return RoutingState{
		Shared: RoutingProfile{Providers: map[string]ProviderRouting{
			ProviderClaude: {Mode: "subscription", APICredential: fallbackClaudeCredential, FallbackTarget: fallbackTargetAPI},
			ProviderCodex:  {Mode: "subscription", APICredential: fallbackCodexCredential, FallbackTarget: fallbackTargetAPI},
		}},
		KeyProfiles: []KeyRoutingProfile{{
			KeyHash: usage.HashAPIKey(fallbackKeyedClientKey),
			Profile: RoutingProfile{Providers: map[string]ProviderRouting{
				ProviderClaude: {Mode: routingModeAPI, APICredential: fallbackClaudeCredential, FallbackTarget: "off"},
			}},
		}},
		APICredentials: map[string][]APICredential{
			ProviderClaude: {{AuthIndex: fallbackClaudeCredential, Label: "Mac mini Claude"}},
			ProviderCodex:  {{AuthIndex: fallbackCodexCredential, Label: "Mac mini Codex"}},
		},
	}
}

func apiKeyEvent(provider, authIndex, keyHash string, offset time.Duration) usage.Event {
	return usage.Event{
		Provider:       provider,
		AuthType:       "apikey",
		AuthIndex:      authIndex,
		APIKeyHash:     keyHash,
		RequestedModel: provider + "-model",
		TimestampMS:    fallbackBase.Add(offset).UnixMilli(),
	}
}

func claudeOnCodexEvent(offset time.Duration) usage.Event {
	return usage.Event{
		Provider:       "codex",
		AuthType:       "oauth",
		AuthIndex:      "codex-sub-1",
		RequestedModel: "claude-opus-4-1",
		TimestampMS:    fallbackBase.Add(offset).UnixMilli(),
	}
}

func newRoutedFallbackDetector() *FallbackDetector {
	d := NewFallbackDetector(FallbackState{})
	d.SetRouting(fallbackRouting())
	return d
}

func firingFallback(conditions []Condition) map[string]Condition {
	out := make(map[string]Condition)
	for _, c := range conditions {
		if c.Severity != SeverityNone {
			out[c.Key] = c
		}
	}
	return out
}

func TestFallbackDetectorClassification(t *testing.T) {
	sharedKey := usage.HashAPIKey("sk-test-shared-client-000000000000000000000000000000000000000000000")
	keyedHash := usage.HashAPIKey(fallbackKeyedClientKey)
	cases := []struct {
		name       string
		event      usage.Event
		wantKey    string
		wantTarget string
	}{
		{
			name:       "shared profile api-key fallback",
			event:      apiKeyEvent("claude", fallbackClaudeCredential, sharedKey, 0),
			wantKey:    "fallback:claude",
			wantTarget: "Mac mini Claude",
		},
		{
			name:       "shared profile codex api-key fallback",
			event:      apiKeyEvent("codex", fallbackCodexCredential, "", 0),
			wantKey:    "fallback:codex",
			wantTarget: "Mac mini Codex",
		},
		{
			name:  "key profile with fallback off and the credential in mode api is not counted",
			event: apiKeyEvent("claude", fallbackClaudeCredential, keyedHash, 0),
		},
		{
			name:  "uppercase APIKeyHash still matches the key profile",
			event: apiKeyEvent("claude", fallbackClaudeCredential, strings.ToUpper(keyedHash), 0),
		},
		{
			name:       "claude model served by codex counts under claude",
			event:      claudeOnCodexEvent(0),
			wantKey:    "fallback:claude",
			wantTarget: codexFallbackTarget,
		},
		{
			name:  "api-key event on another credential is not a fallback",
			event: apiKeyEvent("claude", "other-api-credential", sharedKey, 0),
		},
		{
			name: "subscription event is not a fallback",
			event: usage.Event{
				Provider: "claude", AuthType: "oauth", AuthIndex: fallbackClaudeCredential,
				RequestedModel: "claude-sonnet-4-5", TimestampMS: fallbackBase.UnixMilli(),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newRoutedFallbackDetector()
			opened := d.Observe(fallbackBase, fallbackSettings(), []usage.Event{tc.event})
			firing := firingFallback(d.Conditions(fallbackBase, fallbackSettings()))
			if tc.wantKey == "" {
				if opened || len(firing) != 0 {
					t.Fatalf("opened=%v firing=%+v, want nothing", opened, firing)
				}
				return
			}
			got, ok := firing[tc.wantKey]
			if !opened || !ok || len(firing) != 1 {
				t.Fatalf("opened=%v firing=%+v, want %s", opened, firing, tc.wantKey)
			}
			if got.Severity != SeverityWarning || got.Data.Target != tc.wantTarget || got.Data.RequestCount != 1 {
				t.Fatalf("condition = %+v", got)
			}
		})
	}
}

func TestFallbackDetectorModeAndTargetRules(t *testing.T) {
	cases := []struct {
		name    string
		routing ProviderRouting
		want    bool
	}{
		{name: "subscription with api fallback", routing: ProviderRouting{Mode: "subscription", APICredential: fallbackClaudeCredential, FallbackTarget: "api"}, want: true},
		{name: "empty mode defaults to subscription", routing: ProviderRouting{APICredential: fallbackClaudeCredential, FallbackTarget: "api"}, want: true},
		{name: "mode api is the primary route", routing: ProviderRouting{Mode: "api", APICredential: fallbackClaudeCredential, FallbackTarget: "api"}},
		{name: "fallback off", routing: ProviderRouting{Mode: "subscription", APICredential: fallbackClaudeCredential, FallbackTarget: "off"}},
		{name: "fallback codex", routing: ProviderRouting{Mode: "subscription", APICredential: fallbackClaudeCredential, FallbackTarget: "codex"}},
		{name: "provider disabled", routing: ProviderRouting{Disabled: true, APICredential: fallbackClaudeCredential, FallbackTarget: "api"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := NewFallbackDetector(FallbackState{})
			d.SetRouting(RoutingState{Shared: RoutingProfile{Providers: map[string]ProviderRouting{ProviderClaude: tc.routing}}})
			got := d.Observe(fallbackBase, fallbackSettings(), []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 0)})
			if got != tc.want {
				t.Fatalf("opened = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFallbackDetectorEpisodeCountAndClose(t *testing.T) {
	d := newRoutedFallbackDetector()
	settings := fallbackSettings()

	if !d.Observe(fallbackBase, settings, []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 0)}) {
		t.Fatal("the first event must open an episode")
	}
	if d.Observe(fallbackBase.Add(5*time.Minute), settings, []usage.Event{
		apiKeyEvent("claude", fallbackClaudeCredential, "", 4*time.Minute),
		claudeOnCodexEvent(5 * time.Minute),
	}) {
		t.Fatal("events joining an open episode must not report a new one")
	}
	if d.Observe(fallbackBase.Add(19*time.Minute), settings, []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 18*time.Minute)}) {
		t.Fatal("an event within the quiet window must join the episode")
	}

	engine := NewEngine(State{})
	fired := engine.Apply(fallbackBase.Add(19*time.Minute), KindFallback, d.Conditions(fallbackBase.Add(19*time.Minute), settings))
	if len(fired) != 1 || fired[0].Type != TransitionFired || fired[0].Key != "fallback:claude" {
		t.Fatalf("fired = %+v", fired)
	}

	// 14:59 after the last event the episode is still open.
	stillOpen := fallbackBase.Add(18*time.Minute + 14*time.Minute + 59*time.Second)
	if got := firingFallback(d.Conditions(stillOpen, settings)); len(got) != 1 {
		t.Fatalf("episode closed early: %+v", got)
	}
	if got := engine.Apply(stillOpen, KindFallback, d.Conditions(stillOpen, settings)); len(got) != 0 {
		t.Fatalf("open episode transitions = %+v", got)
	}

	closed := fallbackBase.Add(18*time.Minute + 15*time.Minute)
	resolved := engine.Apply(closed, KindFallback, d.Conditions(closed, settings))
	if len(resolved) != 1 || resolved[0].Type != TransitionResolved {
		t.Fatalf("resolved = %+v", resolved)
	}
	data := resolved[0].Data
	if data.RequestCount != 4 {
		t.Fatalf("request count = %d, want 4", data.RequestCount)
	}
	if got := time.Duration(data.LastAtMS-data.StartedAtMS) * time.Millisecond; got != 18*time.Minute {
		t.Fatalf("episode duration = %v, want 18m", got)
	}
	if got := engine.Apply(closed.Add(time.Minute), KindFallback, d.Conditions(closed.Add(time.Minute), settings)); len(got) != 0 {
		t.Fatalf("closed episode re-sent: %+v", got)
	}

	// A later event opens a fresh episode.
	later := closed.Add(time.Hour)
	if !d.Observe(later, settings, []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", later.Sub(fallbackBase))}) {
		t.Fatal("an event after the quiet window must open a new episode")
	}
	if got := firingFallback(d.Conditions(later, settings))["fallback:claude"]; got.Data.RequestCount != 1 {
		t.Fatalf("new episode = %+v", got)
	}
}

func TestFallbackDetectorEpisodeReplacedBeforeEvaluationResolvesFirst(t *testing.T) {
	d := newRoutedFallbackDetector()
	settings := fallbackSettings()
	engine := NewEngine(State{})

	d.Observe(fallbackBase, settings, []usage.Event{
		apiKeyEvent("claude", fallbackClaudeCredential, "", 0),
		apiKeyEvent("claude", fallbackClaudeCredential, "", 0),
	})
	engine.Apply(fallbackBase, KindFallback, d.Conditions(fallbackBase, settings))

	// The quiet window ends and a new request arrives before the next
	// evaluation: the first episode is replaced unseen.
	reopened := fallbackBase.Add(15*time.Minute + 30*time.Second)
	if !d.Observe(reopened, settings, []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", reopened.Sub(fallbackBase))}) {
		t.Fatal("the event after the quiet window must open a new episode")
	}
	got := engine.Apply(reopened, KindFallback, d.Conditions(reopened, settings))
	requireTransitions(t, got, "fallback:claude/resolved", "fallback:claude/fired")
	if got[0].Data.RequestCount != 2 || got[1].Data.RequestCount != 1 {
		t.Fatalf("episode counts = %d then %d, want 2 then 1", got[0].Data.RequestCount, got[1].Data.RequestCount)
	}
}

func TestFallbackDetectorTwoReplacementsKeepTheEvaluatedEpisode(t *testing.T) {
	d := newRoutedFallbackDetector()
	settings := fallbackSettings()
	engine := NewEngine(State{})
	event := func(at time.Time) []usage.Event {
		return []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", at.Sub(fallbackBase))}
	}

	d.Observe(fallbackBase, settings, append(event(fallbackBase), event(fallbackBase)...))
	engine.Apply(fallbackBase, KindFallback, d.Conditions(fallbackBase, settings))

	// Before the next evaluation the episode gains a request and goes quiet,
	// a second one opens and goes quiet, and a third one opens.
	joined := fallbackBase.Add(time.Minute)
	d.Observe(joined, settings, event(joined))
	second := joined.Add(15*time.Minute + 30*time.Second)
	if !d.Observe(second, settings, event(second)) {
		t.Fatal("the event after the quiet window must open a second episode")
	}
	third := second.Add(15*time.Minute + 30*time.Second)
	if !d.Observe(third, settings, event(third)) {
		t.Fatal("the event after the quiet window must open a third episode")
	}
	got := engine.Apply(third, KindFallback, d.Conditions(third, settings))
	requireTransitions(t, got, "fallback:claude/resolved", "fallback:claude/fired")
	if got[0].Data.RequestCount != 3 || got[1].Data.RequestCount != 1 {
		t.Fatalf("episode counts = %d then %d, want 3 then 1", got[0].Data.RequestCount, got[1].Data.RequestCount)
	}

	// The replaced episode is reported once.
	if conditions := d.Conditions(third, settings); len(conditions) != 1 || conditions[0].Replaced != nil {
		t.Fatalf("conditions after the evaluation = %+v", conditions)
	}
}

func TestFallbackDetectorUnsupportedRoutingIsNoFallback(t *testing.T) {
	d := NewFallbackDetector(FallbackState{})
	routing := fallbackRouting()
	routing.Unsupported = true // Home or a scheduler plugin routes
	d.SetRouting(routing)
	if d.Observe(fallbackBase, fallbackSettings(), []usage.Event{
		apiKeyEvent("claude", fallbackClaudeCredential, "", 0),
		claudeOnCodexEvent(0),
	}) {
		t.Fatal("traffic while profiles are unsupported must not open a fallback episode")
	}
	if got := d.Conditions(fallbackBase, fallbackSettings()); len(got) != 0 {
		t.Fatalf("conditions = %+v", got)
	}
}

func TestFallbackDetectorStaleBacklogDoesNotOpen(t *testing.T) {
	d := newRoutedFallbackDetector()
	now := fallbackBase.Add(time.Hour)
	stale := apiKeyEvent("claude", fallbackClaudeCredential, "", 0)
	if d.Observe(now, fallbackSettings(), []usage.Event{stale}) {
		t.Fatal("an event older than the quiet window opened an episode")
	}
	if got := d.Conditions(now, fallbackSettings()); len(got) != 0 {
		t.Fatalf("conditions = %+v", got)
	}

	// A backlog event inside the window still opens.
	fresh := apiKeyEvent("claude", fallbackClaudeCredential, "", 50*time.Minute)
	if !d.Observe(now, fallbackSettings(), []usage.Event{fresh}) {
		t.Fatal("a recent event must open an episode")
	}
}

func TestFallbackDetectorFutureTimestampDoesNotExtendEpisode(t *testing.T) {
	d := newRoutedFallbackDetector()
	d.Observe(fallbackBase, fallbackSettings(), []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 2*time.Hour)})
	if got := firingFallback(d.Conditions(fallbackBase.Add(15*time.Minute), fallbackSettings())); len(got) != 0 {
		t.Fatalf("a skewed event kept the episode open: %+v", got)
	}
}

func TestFallbackDetectorIgnoresAPIKeyEventsWithoutRouting(t *testing.T) {
	logs := captureLogs(t)
	d := NewFallbackDetector(FallbackState{})
	events := []usage.Event{
		apiKeyEvent("claude", fallbackClaudeCredential, "", 0),
		apiKeyEvent("codex", fallbackCodexCredential, "", 0),
	}
	// Observed twice: the "no routing yet" line is logged only once.
	for i := 0; i < 2; i++ {
		if d.Observe(fallbackBase, fallbackSettings(), events) {
			t.Fatal("api-key events opened an episode without routing data")
		}
	}
	if got := strings.Count(logs.String(), "routing poll"); got != 1 {
		t.Fatalf("log lines = %d, want 1: %q", got, logs.String())
	}

	// The Claude->Codex rule needs no routing data.
	if !d.Observe(fallbackBase, fallbackSettings(), []usage.Event{claudeOnCodexEvent(0)}) {
		t.Fatal("the claude->codex leg must not depend on routing data")
	}

	d.SetRouting(fallbackRouting())
	if !d.Observe(fallbackBase, fallbackSettings(), []usage.Event{apiKeyEvent("codex", fallbackCodexCredential, "", 0)}) {
		t.Fatal("api-key events must count once routing is known")
	}
}

func TestFallbackDetectorResetDropsEpisodesAndRouting(t *testing.T) {
	d := newRoutedFallbackDetector()
	d.Observe(fallbackBase, fallbackSettings(), []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 0)})
	d.Reset()
	if got := d.Conditions(fallbackBase, fallbackSettings()); len(got) != 0 {
		t.Fatalf("conditions after reset = %+v", got)
	}
	if d.Observe(fallbackBase, fallbackSettings(), []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 0)}) {
		t.Fatal("reset must drop the routing too")
	}
}

func TestFallbackDetectorStateRoundTripKeepsOpenEpisode(t *testing.T) {
	d := newRoutedFallbackDetector()
	d.Observe(fallbackBase, fallbackSettings(), []usage.Event{
		apiKeyEvent("claude", fallbackClaudeCredential, "", 0),
		apiKeyEvent("claude", fallbackClaudeCredential, "", time.Minute),
	})
	now := fallbackBase.Add(2 * time.Minute)

	engine := NewEngine(State{})
	if got := engine.Apply(now, KindFallback, d.Conditions(now, fallbackSettings())); len(got) != 1 || got[0].Type != TransitionFired {
		t.Fatalf("first apply = %+v", got)
	}
	if err := engine.SetDetectorState(fallbackDetectorName, d.State()); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(engine.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fallbackKeyedClientKey) {
		t.Fatal("a raw client key reached the persisted state")
	}

	var restoredState State
	if err := json.Unmarshal(raw, &restoredState); err != nil {
		t.Fatal(err)
	}
	restoredEngine := NewEngine(restoredState)
	var fallbackState FallbackState
	if err := restoredEngine.DetectorState(fallbackDetectorName, &fallbackState); err != nil || len(fallbackState.Episodes) == 0 {
		t.Fatalf("detector state = %+v, err %v", fallbackState, err)
	}
	restored := NewFallbackDetector(fallbackState)

	later := now.Add(time.Minute)
	if got := restoredEngine.Apply(later, KindFallback, restored.Conditions(later, fallbackSettings())); len(got) != 0 {
		t.Fatalf("restart re-sent or resolved: %+v", got)
	}

	// Events after the restart join the restored episode instead of opening one.
	restored.SetRouting(fallbackRouting())
	if restored.Observe(later, fallbackSettings(), []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", 3*time.Minute)}) {
		t.Fatal("a restored open episode was reported as new")
	}
	if got := firingFallback(restored.Conditions(later, fallbackSettings()))["fallback:claude"]; got.Data.RequestCount != 3 || got.Data.Target != "Mac mini Claude" {
		t.Fatalf("restored episode = %+v", got)
	}
}

func TestFallbackDetectorClosedEpisodeStaysClosedUnderALongerWindow(t *testing.T) {
	d := newRoutedFallbackDetector()
	short := appmodel.AlertSettings{FallbackQuietMinutes: 2}
	long := fallbackSettings()
	engine := NewEngine(State{})
	event := func(at time.Time) []usage.Event {
		return []usage.Event{apiKeyEvent("claude", fallbackClaudeCredential, "", at.Sub(fallbackBase))}
	}

	d.Observe(fallbackBase, short, event(fallbackBase))
	requireTransitions(t, engine.Apply(fallbackBase, KindFallback, d.Conditions(fallbackBase, short)), "fallback:claude/fired")
	ended := fallbackBase.Add(2 * time.Minute)
	requireTransitions(t, engine.Apply(ended, KindFallback, d.Conditions(ended, short)), "fallback:claude/resolved")

	// The window grows to 15 minutes: the resolved episode is not announced
	// again, and a new request opens a new episode instead of joining it.
	later := fallbackBase.Add(3 * time.Minute)
	requireTransitions(t, engine.Apply(later, KindFallback, d.Conditions(later, long)))
	if !d.Observe(later, long, event(later)) {
		t.Fatal("a request after the reported end joined the closed episode")
	}
	got := engine.Apply(later, KindFallback, d.Conditions(later, long))
	requireTransitions(t, got, "fallback:claude/fired")
	if got[0].Data.RequestCount != 1 || got[0].Data.StartedAtMS != later.UnixMilli() {
		t.Fatalf("new episode = %+v", got[0].Data)
	}
}
