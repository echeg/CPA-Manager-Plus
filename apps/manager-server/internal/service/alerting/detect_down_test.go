package alerting

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

var downBase = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func downAt(offset time.Duration) int64 { return downBase.Add(offset).UnixMilli() }

func subEvent(authIndex string, offset time.Duration, status int) usage.Event {
	return usage.Event{
		Provider:          "claude",
		AuthType:          "oauth",
		AuthIndex:         authIndex,
		AuthLabelSnapshot: "alice@example.com",
		TimestampMS:       downAt(offset),
		Failed:            status != 200,
		FailStatusCode: func() int {
			if status == 200 {
				return 0
			}
			return status
		}(),
	}
}

func downSettings() appmodel.AlertSettings {
	return appmodel.AlertSettings{DownAfterMinutes: 5}
}

func downKeys(conditions []Condition) []string {
	keys := make([]string, 0, len(conditions))
	for _, c := range conditions {
		keys = append(keys, c.Key)
	}
	return keys
}

func TestDownDetectorScenarios(t *testing.T) {
	const key = "down:claude:a1"
	cases := []struct {
		name    string
		batches [][]usage.Event
		now     time.Duration
		want    []string
	}{
		{
			name: "token expiry 401 then 200 within 1s never fires",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 401),
				subEvent("a1", 500*time.Millisecond, 200),
				subEvent("a1", time.Minute, 401),
				subEvent("a1", time.Minute+time.Second, 401),
				subEvent("a1", time.Minute+1500*time.Millisecond, 200),
			}},
			now:  time.Hour,
			want: nil,
		},
		{
			name: "three failures over five minutes fire",
			batches: [][]usage.Event{
				{subEvent("a1", 0, 502)},
				{subEvent("a1", 2*time.Minute, 401)},
				{subEvent("a1", 4*time.Minute, 503)},
			},
			now:  5 * time.Minute,
			want: []string{key},
		},
		{
			name: "three failures not yet past the delay do not fire",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 502),
				subEvent("a1", time.Minute, 502),
				subEvent("a1", 2*time.Minute, 502),
			}},
			now:  4*time.Minute + 59*time.Second,
			want: nil,
		},
		{
			name: "two failures past the delay do not fire",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 502),
				subEvent("a1", time.Minute, 502),
			}},
			now:  time.Hour,
			want: nil,
		},
		{
			name: "three failures replayed in one batch with six-minute-old timestamps fire",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 502),
				subEvent("a1", time.Second, 502),
				subEvent("a1", 2*time.Second, 502),
			}},
			now:  6 * time.Minute,
			want: []string{key},
		},
		{
			name: "429 and 400 are ignored",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 429),
				subEvent("a1", time.Minute, 400),
				subEvent("a1", 2*time.Minute, 429),
				subEvent("a1", 3*time.Minute, 404),
			}},
			now:  time.Hour,
			want: nil,
		},
		{
			name: "5xx 429 5xx 5xx counts three",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 500),
				subEvent("a1", time.Minute, 429),
				subEvent("a1", 2*time.Minute, 502),
				subEvent("a1", 3*time.Minute, 504),
			}},
			now:  5 * time.Minute,
			want: []string{key},
		},
		{
			name: "403 408 and transport status 0 count",
			batches: [][]usage.Event{{
				subEvent("a1", 0, 403),
				subEvent("a1", time.Minute, 408),
				{Provider: "claude", AuthType: "oauth", AuthIndex: "a1", TimestampMS: downAt(2 * time.Minute), Failed: true},
			}},
			now:  5 * time.Minute,
			want: []string{key},
		},
		{
			name: "a success resolves",
			batches: [][]usage.Event{
				{subEvent("a1", 0, 502), subEvent("a1", time.Minute, 502), subEvent("a1", 2*time.Minute, 502)},
				{subEvent("a1", 6*time.Minute, 200)},
			},
			now:  7 * time.Minute,
			want: nil,
		},
		{
			name: "a stale success older than the failures does not resolve",
			batches: [][]usage.Event{
				{subEvent("a1", 0, 502), subEvent("a1", time.Minute, 502), subEvent("a1", 2*time.Minute, 502)},
				{subEvent("a1", 30*time.Second, 200)},
			},
			now:  7 * time.Minute,
			want: []string{key},
		},
		{
			name: "a stale failure does not count",
			batches: [][]usage.Event{
				{subEvent("a1", 0, 502), subEvent("a1", time.Minute, 200), subEvent("a1", 2*time.Minute, 502), subEvent("a1", 3*time.Minute, 502)},
				{subEvent("a1", 30*time.Second, 502)},
			},
			now:  time.Hour,
			want: nil,
		},
		{
			name: "apikey events are ignored",
			batches: [][]usage.Event{{
				{Provider: "claude", AuthType: "apikey", AuthIndex: "k1", TimestampMS: downAt(0), Failed: true, FailStatusCode: 502},
				{Provider: "claude", AuthType: "apikey", AuthIndex: "k1", TimestampMS: downAt(time.Minute), Failed: true, FailStatusCode: 502},
				{Provider: "claude", AuthType: "apikey", AuthIndex: "k1", TimestampMS: downAt(2 * time.Minute), Failed: true, FailStatusCode: 502},
			}},
			now:  time.Hour,
			want: nil,
		},
		{
			name: "other providers and events without auth index are ignored",
			batches: [][]usage.Event{{
				{Provider: "gemini", AuthType: "oauth", AuthIndex: "g1", TimestampMS: downAt(0), Failed: true, FailStatusCode: 502},
				{Provider: "gemini", AuthType: "oauth", AuthIndex: "g1", TimestampMS: downAt(time.Minute), Failed: true, FailStatusCode: 502},
				{Provider: "gemini", AuthType: "oauth", AuthIndex: "g1", TimestampMS: downAt(2 * time.Minute), Failed: true, FailStatusCode: 502},
				{Provider: "claude", AuthType: "oauth", TimestampMS: downAt(0), Failed: true, FailStatusCode: 502},
				{Provider: "claude", AuthType: "oauth", TimestampMS: downAt(time.Minute), Failed: true, FailStatusCode: 502},
				{Provider: "claude", AuthType: "oauth", TimestampMS: downAt(2 * time.Minute), Failed: true, FailStatusCode: 502},
			}},
			now:  time.Hour,
			want: nil,
		},
		{
			name: "provider and auth type are matched case-insensitively",
			batches: [][]usage.Event{{
				{Provider: " Codex ", AuthType: "OAuth", AuthIndex: "c1", TimestampMS: downAt(0), Failed: true, FailStatusCode: 502},
				{Provider: "CODEX", AuthType: "oauth", AuthIndex: "c1", TimestampMS: downAt(time.Minute), Failed: true, FailStatusCode: 502},
				{Provider: "codex", AuthType: "oauth", AuthIndex: "c1", TimestampMS: downAt(2 * time.Minute), Failed: true, FailStatusCode: 502},
			}},
			now:  10 * time.Minute,
			want: []string{"down:codex:c1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := NewDownDetector(DownState{})
			for _, batch := range tc.batches {
				d.Observe(batch)
			}
			got := downKeys(d.Conditions(downBase.Add(tc.now), downSettings()))
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("conditions = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDownDetectorConditionData(t *testing.T) {
	d := NewDownDetector(DownState{})
	long := strings.Repeat("x", maxFailSummaryRunes+50)
	events := []usage.Event{
		subEvent("a1", 0, 502),
		subEvent("a1", time.Minute, 503),
		subEvent("a1", 2*time.Minute, 401),
	}
	events[2].FailSummary = "  " + long + "  "
	events[2].FailBody = "SECRET-BODY"
	d.Observe(events)

	conditions := d.Conditions(downBase.Add(10*time.Minute), downSettings())
	if len(conditions) != 1 {
		t.Fatalf("conditions = %+v", conditions)
	}
	c := conditions[0]
	if c.Kind != KindDown || c.Severity != SeverityCritical {
		t.Fatalf("condition = %+v", c)
	}
	want := AlertData{
		Provider:         ProviderClaude,
		AuthIndex:        "a1",
		Label:            "alice@example.com",
		FailureCount:     3,
		FirstFailureAtMS: downAt(0),
		LastStatusCode:   401,
		LastFailSummary:  truncateRunes(long, maxFailSummaryRunes),
	}
	if c.Data != want {
		t.Fatalf("data = %+v, want %+v", c.Data, want)
	}
	raw, err := json.Marshal(d.State())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET-BODY") {
		t.Fatalf("state leaks FailBody: %s", raw)
	}
}

func TestDownDetectorLabelFallsBackToAccount(t *testing.T) {
	d := NewDownDetector(DownState{})
	var events []usage.Event
	for i := 0; i < 3; i++ {
		e := subEvent("a1", time.Duration(i)*time.Minute, 502)
		e.AuthLabelSnapshot = ""
		e.AccountSnapshot = "acct@example.com"
		events = append(events, e)
	}
	d.Observe(events)
	conditions := d.Conditions(downBase.Add(10*time.Minute), downSettings())
	if len(conditions) != 1 || conditions[0].Data.Label != "acct@example.com" {
		t.Fatalf("conditions = %+v", conditions)
	}
}

func TestDownDetectorHonoursDownAfterSetting(t *testing.T) {
	d := NewDownDetector(DownState{})
	d.Observe([]usage.Event{subEvent("a1", 0, 502), subEvent("a1", time.Second, 502), subEvent("a1", 2*time.Second, 502)})
	settings := appmodel.AlertSettings{DownAfterMinutes: 15}
	if got := d.Conditions(downBase.Add(14*time.Minute), settings); len(got) != 0 {
		t.Fatalf("fired before 15 min: %+v", got)
	}
	if got := d.Conditions(downBase.Add(15*time.Minute), settings); len(got) != 1 {
		t.Fatalf("did not fire at 15 min: %+v", got)
	}
	// An out-of-range value falls back to the default 5 minutes.
	if got := d.Conditions(downBase.Add(5*time.Minute), appmodel.AlertSettings{}); len(got) != 1 {
		t.Fatalf("default delay not applied: %+v", got)
	}
}

func TestDownDetectorPrune(t *testing.T) {
	failing := func(d *DownDetector, authIndex string) {
		d.Observe([]usage.Event{subEvent(authIndex, 0, 502), subEvent(authIndex, time.Minute, 502), subEvent(authIndex, 2*time.Minute, 502)})
	}
	d := NewDownDetector(DownState{})
	failing(d, "a1")
	failing(d, "a2")
	failing(d, "a3")
	now := downBase.Add(10 * time.Minute)
	if got := downKeys(d.Conditions(now, downSettings())); len(got) != 3 {
		t.Fatalf("conditions = %v", got)
	}

	d.Prune(now, []CredentialState{
		{Provider: ProviderClaude, AuthIndex: "a1", AuthType: AuthTypeOAuth},
		{Provider: ProviderClaude, AuthIndex: "a2", AuthType: AuthTypeOAuth, Disabled: true},
		// a3 was removed from CPA.
	})
	conditions := d.Conditions(now, downSettings())
	var firing, removed []string
	for _, c := range conditions {
		switch {
		case c.Severity == SeverityCritical:
			firing = append(firing, c.Key)
		case c.Severity == SeverityNone && c.Data.Removed:
			removed = append(removed, c.Key)
		default:
			t.Fatalf("unexpected condition %+v", c)
		}
	}
	if strings.Join(firing, ",") != "down:claude:a1" || strings.Join(removed, ",") != "down:claude:a2,down:claude:a3" {
		t.Fatalf("after prune: firing %v, removed %v", firing, removed)
	}
	// The removal is reported once.
	if got := downKeys(d.Conditions(now, downSettings())); strings.Join(got, ",") != "down:claude:a1" {
		t.Fatalf("second evaluation after prune = %v", got)
	}

	// The engine resolves the pruned keys.
	engine := NewEngine(State{})
	d2 := NewDownDetector(DownState{})
	failing(d2, "a1")
	failing(d2, "a2")
	engine.Apply(now, KindDown, d2.Conditions(now, downSettings()))
	d2.Prune(now, []CredentialState{{Provider: ProviderClaude, AuthIndex: "a1", AuthType: AuthTypeOAuth, Disabled: true}})
	transitions := engine.Apply(now.Add(time.Minute), KindDown, d2.Conditions(now.Add(time.Minute), downSettings()))
	if len(transitions) != 2 || transitions[0].Type != TransitionResolved || transitions[1].Type != TransitionResolved {
		t.Fatalf("transitions = %+v", transitions)
	}
	for _, tr := range transitions {
		if !tr.Data.Removed {
			t.Fatalf("a pruned credential must resolve as removed: %+v", tr)
		}
		if text := RenderTransition(LanguageEN, tr, now, time.UTC).Text; !strings.Contains(text, "was disabled or removed in CPA") {
			t.Fatalf("resolve message = %q", text)
		}
	}
}

func TestDownDetectorStateRoundTripKeepsFiringCondition(t *testing.T) {
	d := NewDownDetector(DownState{})
	d.Observe([]usage.Event{subEvent("a1", 0, 502), subEvent("a1", time.Minute, 502), subEvent("a1", 2*time.Minute, 502)})
	now := downBase.Add(10 * time.Minute)

	engine := NewEngine(State{})
	if got := engine.Apply(now, KindDown, d.Conditions(now, downSettings())); len(got) != 1 || got[0].Type != TransitionFired {
		t.Fatalf("first apply = %+v", got)
	}
	if err := engine.SetDetectorState(downDetectorName, d.State()); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(engine.Snapshot())
	if err != nil {
		t.Fatal(err)
	}

	var restoredState State
	if err := json.Unmarshal(raw, &restoredState); err != nil {
		t.Fatal(err)
	}
	restoredEngine := NewEngine(restoredState)
	var downState DownState
	if err := restoredEngine.DetectorState(downDetectorName, &downState); err != nil || len(downState.Credentials) == 0 {
		t.Fatalf("detector state = %+v, err %v", downState, err)
	}
	restored := NewDownDetector(downState)

	later := now.Add(time.Minute)
	if got := restoredEngine.Apply(later, KindDown, restored.Conditions(later, downSettings())); len(got) != 0 {
		t.Fatalf("restart re-sent or resolved: %+v", got)
	}

	// A stale success older than the persisted failures still does not resolve.
	restored.Observe([]usage.Event{subEvent("a1", 30*time.Second, 200)})
	if got := restored.Conditions(later, downSettings()); len(got) != 1 {
		t.Fatalf("stale success resolved after restore: %+v", got)
	}
	// A fresh success does.
	restored.Observe([]usage.Event{subEvent("a1", 11*time.Minute, 200)})
	got := restoredEngine.Apply(later.Add(time.Minute), KindDown, restored.Conditions(later.Add(time.Minute), downSettings()))
	if len(got) != 1 || got[0].Type != TransitionResolved {
		t.Fatalf("fresh success did not resolve: %+v", got)
	}
}

func TestDownDetectorReset(t *testing.T) {
	d := NewDownDetector(DownState{Credentials: map[string]downCredential{
		"a1": {Provider: ProviderClaude, Failures: 3, FirstFailureAtMS: downAt(0), NewestEventAtMS: downAt(2 * time.Minute)},
		"":   {Provider: ProviderClaude, Failures: 3, FirstFailureAtMS: downAt(0)},
	}})
	if got := d.Conditions(downBase.Add(10*time.Minute), downSettings()); len(got) != 1 {
		t.Fatalf("restored conditions = %+v", got)
	}
	d.Reset()
	if got := d.Conditions(downBase.Add(10*time.Minute), downSettings()); len(got) != 0 {
		t.Fatalf("conditions after reset = %+v", got)
	}
	if len(d.State().Credentials) != 0 {
		t.Fatalf("state after reset = %+v", d.State())
	}
}

func revokedCredential(authIndex string) CredentialState {
	return CredentialState{Provider: ProviderClaude, AuthIndex: authIndex, AuthType: AuthTypeOAuth, Label: "Alice",
		Status: "error", Unavailable: true, RequiresSignIn: true, StatusMessage: "unauthorized (refresh token invalid)"}
}

func healthyCredential(authIndex string) CredentialState {
	return CredentialState{Provider: ProviderClaude, AuthIndex: authIndex, AuthType: AuthTypeOAuth, Label: "Alice", Status: "active"}
}

// CPA stops routing to a subscription whose refresh token upstream rejected,
// so only the one 401 that found it out is ever seen as an event.
func TestDownDetectorRevokedSubscriptionFiresFromThePoll(t *testing.T) {
	d := NewDownDetector(DownState{})
	engine := NewEngine(State{})
	d.Observe([]usage.Event{subEvent("a1", 0, 401)})
	d.Prune(downBase.Add(time.Minute), []CredentialState{revokedCredential("a1")})
	if got := d.Conditions(downBase.Add(5*time.Minute+59*time.Second), downSettings()); len(got) != 0 {
		t.Fatalf("fired before the delay: %+v", got)
	}

	now := downBase.Add(6 * time.Minute)
	d.Prune(now, []CredentialState{revokedCredential("a1")})
	conditions := d.Conditions(now, downSettings())
	want := AlertData{Provider: ProviderClaude, AuthIndex: "a1", Label: "alice@example.com", FailureCount: 1,
		FirstFailureAtMS: downAt(0), LastStatusCode: 401, CPAStatus: "unauthorized (refresh token invalid)"}
	if len(conditions) != 1 || conditions[0].Key != "down:claude:a1" || conditions[0].Severity != SeverityCritical || conditions[0].Data != want {
		t.Fatalf("conditions = %+v", conditions)
	}
	if got := engine.Apply(now, KindDown, conditions); len(got) != 1 || got[0].Type != TransitionFired {
		t.Fatalf("fire = %+v", got)
	}

	// A success seen before the next poll neither resolves nor flaps: only a
	// poll clears the auth failure.
	d.Observe([]usage.Event{subEvent("a1", 7*time.Minute, 200)})
	if got := engine.Apply(now.Add(2*time.Minute), KindDown, d.Conditions(now.Add(2*time.Minute), downSettings())); len(got) != 0 {
		t.Fatalf("a success before the poll changed the alert: %+v", got)
	}

	// The user signs in again: the next poll resolves it as answering.
	later := now.Add(3 * time.Minute)
	d.Prune(later, []CredentialState{healthyCredential("a1")})
	got := engine.Apply(later, KindDown, d.Conditions(later, downSettings()))
	if len(got) != 1 || got[0].Type != TransitionResolved || got[0].Data.Removed {
		t.Fatalf("resolve = %+v", got)
	}
}

func TestDownDetectorPollAuthFailureNeedsTheDelay(t *testing.T) {
	d := NewDownDetector(DownState{})
	// A 401 the token refresh recovers within a second can be caught by one
	// poll; the next poll clears it before the delay ends.
	d.Prune(downBase, []CredentialState{{Provider: ProviderCodex, AuthIndex: "c1", AuthType: AuthTypeOAuth,
		Status: "error", Unavailable: true, StatusMessage: "unauthorized"}})
	d.Prune(downBase.Add(time.Minute), []CredentialState{{Provider: ProviderCodex, AuthIndex: "c1", AuthType: AuthTypeOAuth, Status: "active"}})
	if got := d.Conditions(downBase.Add(time.Hour), downSettings()); len(got) != 0 {
		t.Fatalf("a cleared auth failure fired: %+v", got)
	}

	// The delay counts from the first poll that showed the failure, without
	// any usage event, and a later poll does not restart it.
	for _, offset := range []time.Duration{2 * time.Minute, 4 * time.Minute, 6 * time.Minute} {
		d.Prune(downBase.Add(offset), []CredentialState{{Provider: ProviderCodex, AuthIndex: "c1", AuthType: AuthTypeOAuth,
			Label: "Codex One", Status: "error", Unavailable: true, StatusMessage: "payment_required"}})
	}
	conditions := d.Conditions(downBase.Add(7*time.Minute), downSettings())
	want := AlertData{Provider: ProviderCodex, AuthIndex: "c1", Label: "Codex One", CPAStatus: "payment_required"}
	if len(conditions) != 1 || conditions[0].Key != "down:codex:c1" || conditions[0].Data != want {
		t.Fatalf("conditions = %+v", conditions)
	}
}

func TestDownDetectorToSSuspensionIsDownNotRemoved(t *testing.T) {
	d := NewDownDetector(DownState{})
	engine := NewEngine(State{})
	banned := CredentialState{Provider: ProviderClaude, AuthIndex: "a1", AuthType: AuthTypeOAuth, Label: "Alice",
		Status: "disabled", Disabled: true, Unavailable: true, StatusMessage: "tos_violation"}
	d.Observe([]usage.Event{subEvent("a1", 0, 403), subEvent("a1", time.Second, 403), subEvent("a1", 2*time.Second, 403)})
	d.Prune(downBase.Add(time.Minute), []CredentialState{banned})
	now := downBase.Add(6 * time.Minute)
	d.Prune(now, []CredentialState{banned})
	conditions := d.Conditions(now, downSettings())
	if len(conditions) != 1 || conditions[0].Severity != SeverityCritical || conditions[0].Data.Removed ||
		conditions[0].Data.CPAStatus != "tos_violation" {
		t.Fatalf("conditions = %+v", conditions)
	}
	if got := engine.Apply(now, KindDown, conditions); len(got) != 1 || got[0].Type != TransitionFired {
		t.Fatalf("fire = %+v", got)
	}

	// Deleted from CPA afterwards, it resolves as removed.
	later := now.Add(time.Minute)
	d.Prune(later, nil)
	got := engine.Apply(later, KindDown, d.Conditions(later, downSettings()))
	if len(got) != 1 || got[0].Type != TransitionResolved || !got[0].Data.Removed {
		t.Fatalf("resolve = %+v", got)
	}
}

func TestDownDetectorPollAuthFailureSurvivesARestart(t *testing.T) {
	d := NewDownDetector(DownState{})
	d.Prune(downBase, []CredentialState{revokedCredential("a1")})
	raw, err := json.Marshal(d.State())
	if err != nil {
		t.Fatal(err)
	}
	var state DownState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	restored := NewDownDetector(state)
	conditions := restored.Conditions(downBase.Add(5*time.Minute), downSettings())
	if len(conditions) != 1 || conditions[0].Data.CPAStatus != "unauthorized (refresh token invalid)" || conditions[0].Data.Label != "Alice" {
		t.Fatalf("restored conditions = %+v", conditions)
	}
}
