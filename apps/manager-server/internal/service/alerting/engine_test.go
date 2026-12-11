package alerting

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

var engineT0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func capacityCondition(severity string, available, total int) Condition {
	return Condition{
		Key:      "capacity:claude",
		Kind:     KindCapacity,
		Severity: severity,
		Data:     AlertData{Provider: ProviderClaude, Available: available, Total: total},
	}
}

func downCondition(authIndex string) Condition {
	return Condition{
		Key:      "down:claude:" + authIndex,
		Kind:     KindDown,
		Severity: SeverityCritical,
		Data:     AlertData{Provider: ProviderClaude, AuthIndex: authIndex, FailureCount: 3},
	}
}

func requireTransitions(t *testing.T, got []Transition, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("transitions = %+v, want %d (%v)", got, len(want), want)
	}
	for i, w := range want {
		if desc := got[i].Key + "/" + got[i].Type; desc != w {
			t.Fatalf("transition %d = %s, want %s", i, desc, w)
		}
	}
}

func TestEngineFireRepeatResolve(t *testing.T) {
	e := NewEngine(State{})
	got := e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	requireTransitions(t, got, "down:claude:a1/fired")
	if got[0].Severity != SeverityCritical || got[0].FiredAtMS != engineT0.UnixMilli() {
		t.Fatalf("fired transition = %+v", got[0])
	}

	if got := e.Apply(engineT0.Add(time.Minute), KindDown, []Condition{downCondition("a1")}); len(got) != 0 {
		t.Fatalf("repeated fire gave %+v", got)
	}

	got = e.Apply(engineT0.Add(2*time.Minute), KindDown, nil)
	requireTransitions(t, got, "down:claude:a1/resolved")
	if got[0].Severity != SeverityCritical || got[0].FiredAtMS != engineT0.UnixMilli() {
		t.Fatalf("resolved transition = %+v", got[0])
	}
	if len(e.Firing()) != 0 {
		t.Fatalf("firing after resolve = %+v", e.Firing())
	}
}

func TestEngineCapacityEscalationAndDeescalation(t *testing.T) {
	e := NewEngine(State{})
	requireTransitions(t, e.Apply(engineT0, KindCapacity, []Condition{capacityCondition(SeverityWarning, 1, 7)}),
		"capacity:claude/fired")

	got := e.Apply(engineT0.Add(time.Minute), KindCapacity, []Condition{capacityCondition(SeverityCritical, 0, 7)})
	requireTransitions(t, got, "capacity:claude/escalated")
	if got[0].Severity != SeverityCritical || got[0].PreviousSeverity != SeverityWarning {
		t.Fatalf("escalation = %+v", got[0])
	}
	if got[0].FiredAtMS != engineT0.UnixMilli() {
		t.Fatalf("escalation lost the first-fired time: %+v", got[0])
	}

	got = e.Apply(engineT0.Add(2*time.Minute), KindCapacity, []Condition{capacityCondition(SeverityWarning, 1, 7)})
	requireTransitions(t, got, "capacity:claude/deescalated")
	if got[0].Severity != SeverityWarning || got[0].PreviousSeverity != SeverityCritical || got[0].Data.Available != 1 {
		t.Fatalf("de-escalation = %+v", got[0])
	}

	// A SeverityNone observation resolves and lends its data to the message.
	got = e.Apply(engineT0.Add(3*time.Minute), KindCapacity, []Condition{capacityCondition(SeverityNone, 2, 7)})
	requireTransitions(t, got, "capacity:claude/resolved")
	if got[0].Data.Available != 2 || got[0].Severity != SeverityWarning {
		t.Fatalf("resolve = %+v", got[0])
	}

	// SeverityNone on a key that is not firing gives nothing.
	if got := e.Apply(engineT0.Add(4*time.Minute), KindCapacity, []Condition{capacityCondition(SeverityNone, 3, 7)}); len(got) != 0 {
		t.Fatalf("non-firing observation gave %+v", got)
	}
}

func TestEngineUnchangedSeverityRefreshesDataSilently(t *testing.T) {
	e := NewEngine(State{})
	fallback := Condition{Key: "fallback:claude", Kind: KindFallback, Severity: SeverityWarning,
		Data: AlertData{Provider: ProviderClaude, RequestCount: 1}}
	e.Apply(engineT0, KindFallback, []Condition{fallback})
	e.ClearDirty()

	if got := e.Apply(engineT0.Add(time.Minute), KindFallback, []Condition{fallback}); len(got) != 0 || e.Dirty() {
		t.Fatalf("unchanged condition: transitions %+v dirty %v", got, e.Dirty())
	}
	fallback.Data.RequestCount = 9
	if got := e.Apply(engineT0.Add(2*time.Minute), KindFallback, []Condition{fallback}); len(got) != 0 || !e.Dirty() {
		t.Fatalf("data change: transitions %+v dirty %v", got, e.Dirty())
	}
	got := e.Apply(engineT0.Add(3*time.Minute), KindFallback, nil)
	requireTransitions(t, got, "fallback:claude/resolved")
	if got[0].Data.RequestCount != 9 {
		t.Fatalf("resolve should carry the latest data, got %+v", got[0].Data)
	}
}

func TestEngineKindNotAppliedKeepsKeys(t *testing.T) {
	e := NewEngine(State{})
	e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	e.Apply(engineT0, KindCapacity, []Condition{capacityCondition(SeverityCritical, 0, 7)})

	// Only capacity is applied; down keeps its key.
	requireTransitions(t, e.Apply(engineT0.Add(time.Minute), KindCapacity, nil), "capacity:claude/resolved")
	firing := e.Firing()
	if len(firing) != 1 || firing[0].Key != "down:claude:a1" {
		t.Fatalf("firing = %+v", firing)
	}

	// Conditions of another kind passed to Apply are ignored.
	if got := e.Apply(engineT0.Add(2*time.Minute), KindCapacity, []Condition{downCondition("a2")}); len(got) != 0 {
		t.Fatalf("foreign-kind condition gave %+v", got)
	}
}

func TestEngineAdoptSilently(t *testing.T) {
	e := NewEngine(State{})
	e.AdoptSilently(engineT0, KindCapacity, []Condition{capacityCondition(SeverityCritical, 0, 7)})
	e.AdoptSilently(engineT0, KindDown, []Condition{downCondition("a1"), downCondition("a2")})
	if e.PendingCount() != 0 || len(e.History()) != 0 {
		t.Fatalf("adoption queued pending %d history %d", e.PendingCount(), len(e.History()))
	}
	if len(e.Firing()) != 3 {
		t.Fatalf("firing = %+v", e.Firing())
	}
	if got := e.Apply(engineT0.Add(time.Minute), KindCapacity, []Condition{capacityCondition(SeverityCritical, 0, 7)}); len(got) != 0 {
		t.Fatalf("adopted condition re-fired: %+v", got)
	}

	// Adoption also drops keys that are no longer true, silently.
	e.AdoptSilently(engineT0.Add(2*time.Minute), KindDown, []Condition{downCondition("a2")})
	if e.PendingCount() != 0 || len(e.Firing()) != 2 {
		t.Fatalf("after re-adoption pending %d firing %+v", e.PendingCount(), e.Firing())
	}
	for _, f := range e.Firing() {
		if f.Key == "down:claude:a2" && f.FiredAtMS != engineT0.UnixMilli() {
			t.Fatalf("re-adoption reset the first-fired time: %+v", f)
		}
	}
}

func TestEnginePendingBookkeeping(t *testing.T) {
	e := NewEngine(State{})
	e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	e.Apply(engineT0.Add(time.Minute), KindCapacity, []Condition{capacityCondition(SeverityWarning, 1, 7)})

	pending := e.Pending()
	if len(pending) != 2 || pending[0].Transition.Key != "down:claude:a1" || pending[1].Transition.Key != "capacity:claude" {
		t.Fatalf("pending not oldest first: %+v", pending)
	}

	// The first send fails, the second succeeds.
	e.MarkFailed(pending[0].ID, "HTTP 502")
	e.MarkSent(pending[1].ID)
	left := e.Pending()
	if len(left) != 1 || left[0].ID != pending[0].ID || left[0].Attempts != 1 || left[0].LastError != "HTTP 502" {
		t.Fatalf("pending after one failure = %+v", left)
	}
	history := e.History()
	if !history[1].Sent || history[1].SendError != "" {
		t.Fatalf("sent history = %+v", history[1])
	}
	// A retried entry stays pending in history: the panel shows "failed"
	// only once the entry is given up.
	if history[0].Sent || history[0].Failed || history[0].SendError != "" {
		t.Fatalf("retrying history = %+v", history[0])
	}

	// Expiry after 24 h gives up with the last send error.
	if expired := e.ExpirePending(engineT0.Add(24 * time.Hour)); len(expired) != 1 || expired[0].ID != pending[0].ID {
		t.Fatalf("expired = %+v", expired)
	}
	if e.PendingCount() != 0 {
		t.Fatalf("pending = %+v", e.Pending())
	}
	if h := e.History()[0]; !h.Failed || h.Sent || h.SendError != "HTTP 502" {
		t.Fatalf("expired history = %+v", h)
	}

	// Unknown ids are ignored.
	e.MarkSent(999)
	e.MarkFailed(999, "x")
	if e.PendingCount() != 0 {
		t.Fatalf("unknown ids changed the queue: %+v", e.Pending())
	}
}

func TestEngineSupersedePending(t *testing.T) {
	e := NewEngine(State{})
	e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	e.Apply(engineT0.Add(time.Minute), KindCapacity, []Condition{capacityCondition(SeverityWarning, 1, 7)})
	e.MarkSent(e.Pending()[1].ID)
	e.ClearDirty()

	if n := e.SupersedePending("", PendingSupersededError); n != 1 {
		t.Fatalf("superseded = %d, want 1", n)
	}
	if e.PendingCount() != 0 || !e.Dirty() {
		t.Fatalf("pending = %+v dirty = %v", e.Pending(), e.Dirty())
	}
	history := e.History()
	if h := history[0]; !h.Failed || h.Sent || h.SendError != PendingSupersededError {
		t.Fatalf("superseded history = %+v", h)
	}
	if h := history[1]; !h.Sent || h.Failed {
		t.Fatalf("a delivered entry must stay delivered: %+v", h)
	}
	if n := e.SupersedePending("", PendingSupersededError); n != 0 {
		t.Fatalf("second supersede = %d", n)
	}

	// An entry dropped while it was being sent, and then acknowledged, was
	// delivered after all.
	e.ClearDirty()
	e.MarkSent(history[0].ID)
	if h := e.History()[0]; !h.Sent || h.Failed || h.SendError != "" || !e.Dirty() {
		t.Fatalf("history of a dropped entry acknowledged later = %+v, dirty = %v", h, e.Dirty())
	}
}

func TestEngineSupersedePendingOfOneKind(t *testing.T) {
	e := NewEngine(State{})
	e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	e.Apply(engineT0.Add(time.Minute), KindCapacity, []Condition{capacityCondition(SeverityWarning, 1, 7)})

	if n := e.SupersedePending(KindCapacity, PendingKindDisabledError); n != 1 {
		t.Fatalf("dropped = %d, want 1", n)
	}
	pending := e.Pending()
	if len(pending) != 1 || pending[0].Transition.Kind != KindDown {
		t.Fatalf("pending after dropping capacity = %+v", pending)
	}
	if h := e.History()[1]; !h.Failed || h.SendError != PendingKindDisabledError {
		t.Fatalf("dropped history = %+v", h)
	}
}

func TestEngineNewEpisodeResolvesThenFires(t *testing.T) {
	episode := func(id int64, count int) Condition {
		return Condition{Key: "fallback:claude", Kind: KindFallback, Severity: SeverityWarning, Episode: id,
			Data: AlertData{Provider: ProviderClaude, RequestCount: count}}
	}
	e := NewEngine(State{})
	requireTransitions(t, e.Apply(engineT0, KindFallback, []Condition{episode(1, 2)}), "fallback:claude/fired")
	e.Apply(engineT0.Add(time.Minute), KindFallback, []Condition{episode(1, 5)})

	// The first episode closed and a second opened between two evaluations.
	got := e.Apply(engineT0.Add(2*time.Minute), KindFallback, []Condition{episode(2, 1)})
	requireTransitions(t, got, "fallback:claude/resolved", "fallback:claude/fired")
	if got[0].Data.RequestCount != 5 || got[0].FiredAtMS != engineT0.UnixMilli() {
		t.Fatalf("resolve of the first episode = %+v", got[0])
	}
	if got[1].Data.RequestCount != 1 || got[1].FiredAtMS != engineT0.Add(2*time.Minute).UnixMilli() {
		t.Fatalf("fire of the second episode = %+v", got[1])
	}
	pending := e.Pending()
	if len(pending) != 3 || pending[1].Transition.Type != TransitionResolved || pending[2].Transition.Type != TransitionFired {
		t.Fatalf("pending order = %+v", pending)
	}

	// The episode survives a state round trip.
	raw, err := json.Marshal(e.Snapshot())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := NewEngine(state).Apply(engineT0.Add(3*time.Minute), KindFallback, []Condition{episode(2, 3)}); len(got) != 0 {
		t.Fatalf("the same episode after a round trip gave %+v", got)
	}
}

func TestEngineExpirePending(t *testing.T) {
	e := NewEngine(State{})
	e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	e.Apply(engineT0.Add(time.Hour), KindDown, []Condition{downCondition("a1"), downCondition("a2")})

	if expired := e.ExpirePending(engineT0.Add(24*time.Hour - time.Millisecond)); len(expired) != 0 {
		t.Fatalf("expired too early: %+v", expired)
	}
	expired := e.ExpirePending(engineT0.Add(24 * time.Hour))
	if len(expired) != 1 || expired[0].Transition.Key != "down:claude:a1" {
		t.Fatalf("expired = %+v", expired)
	}
	if e.PendingCount() != 1 {
		t.Fatalf("pending = %+v", e.Pending())
	}
	if h := e.History()[0]; !h.Failed || h.SendError != pendingExpiredError {
		t.Fatalf("expired history = %+v", h)
	}
}

func TestEngineHistoryCappedAt50(t *testing.T) {
	e := NewEngine(State{})
	for i := 0; i < 40; i++ {
		at := engineT0.Add(time.Duration(i) * time.Minute)
		e.Apply(at, KindDown, []Condition{downCondition(fmt.Sprintf("a%d", i))})
		e.Apply(at.Add(time.Second), KindDown, nil)
	}
	history := e.History()
	if len(history) != maxHistory {
		t.Fatalf("history len = %d, want %d", len(history), maxHistory)
	}
	last := history[len(history)-1]
	if last.Key != "down:claude:a39" || last.Transition != TransitionResolved {
		t.Fatalf("newest history entry = %+v", last)
	}
	if first := history[0]; first.Key != "down:claude:a15" || first.Transition != TransitionFired {
		t.Fatalf("oldest kept history entry = %+v", first)
	}
	// Restoring an oversized history trims it too.
	state := e.Snapshot()
	state.History = append(state.History, state.History...)
	if got := len(NewEngine(state).History()); got != maxHistory {
		t.Fatalf("restored history len = %d", got)
	}
}

func TestEnginePendingCapped(t *testing.T) {
	e := NewEngine(State{})
	for i := 0; i < maxPending+5; i++ {
		e.Apply(engineT0, KindDown, []Condition{downCondition(fmt.Sprintf("a%03d", i))})
		e.Apply(engineT0, KindDown, nil)
	}
	if got := e.PendingCount(); got != maxPending {
		t.Fatalf("pending = %d, want %d", got, maxPending)
	}
	// Each round queues a fire and a resolve; the oldest are evicted, so the
	// queue holds the last maxPending/2 rounds in order.
	pending := e.Pending()
	firstKept := maxPending + 5 - maxPending/2
	if first := pending[0].Transition; first.Key != fmt.Sprintf("down:claude:a%03d", firstKept) || first.Type != TransitionFired {
		t.Fatalf("oldest kept = %s %s, want the fire of a%03d", first.Key, first.Type, firstKept)
	}
	if last := pending[len(pending)-1].Transition; last.Key != fmt.Sprintf("down:claude:a%03d", maxPending+4) || last.Type != TransitionResolved {
		t.Fatalf("newest kept = %s %s", last.Key, last.Type)
	}
}

func TestEngineStateJSONRoundTrip(t *testing.T) {
	e := NewEngine(State{})
	e.SetCPABaseURL("http://cpa.local:8317")
	conditions := []Condition{capacityCondition(SeverityCritical, 0, 7)}
	e.Apply(engineT0, KindCapacity, conditions)
	e.Apply(engineT0, KindDown, []Condition{downCondition("a1")})
	if err := e.SetDetectorState("down", map[string]int{"a1": 3}); err != nil {
		t.Fatal(err)
	}
	pending := e.Pending()
	e.MarkSent(pending[0].ID)

	raw, err := json.Marshal(e.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var restored State
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	r := NewEngine(restored)

	if got := r.Apply(engineT0.Add(time.Minute), KindCapacity, conditions); len(got) != 0 {
		t.Fatalf("restored engine re-fired capacity: %+v", got)
	}
	if got := r.Apply(engineT0.Add(time.Minute), KindDown, []Condition{downCondition("a1")}); len(got) != 0 {
		t.Fatalf("restored engine re-fired down: %+v", got)
	}
	if r.CPABaseURL() != "http://cpa.local:8317" {
		t.Fatalf("base URL = %q", r.CPABaseURL())
	}
	if r.PendingCount() != 1 || r.Pending()[0].ID != pending[1].ID {
		t.Fatalf("restored pending = %+v", r.Pending())
	}
	var down map[string]int
	if err := r.DetectorState("down", &down); err != nil || down["a1"] != 3 {
		t.Fatalf("detector state = %v %v", down, err)
	}
	missing := map[string]int{"untouched": 1}
	if err := r.DetectorState("fallback", &missing); err != nil || len(missing) != 1 || missing["untouched"] != 1 {
		t.Fatalf("missing detector state changed the target: %v %v", missing, err)
	}

	// New ids never collide with restored ones.
	r.Apply(engineT0.Add(2*time.Minute), KindDown, nil)
	newest := r.Pending()[len(r.Pending())-1]
	for _, h := range restored.History {
		if h.ID == newest.ID {
			t.Fatalf("id %d reused after restore", newest.ID)
		}
	}
}

func TestEngineDirtyTracking(t *testing.T) {
	e := NewEngine(State{})
	if e.Dirty() {
		t.Fatal("new engine is dirty")
	}
	e.Apply(engineT0, KindCapacity, nil)
	if e.Dirty() {
		t.Fatal("empty apply made the engine dirty")
	}
	e.SetCPABaseURL("http://a")
	if !e.Dirty() {
		t.Fatal("base URL change not dirty")
	}
	e.ClearDirty()
	e.SetCPABaseURL("http://a")
	if err := e.SetDetectorState("down", map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if !e.Dirty() {
		t.Fatal("detector state change not dirty")
	}
	e.ClearDirty()
	if err := e.SetDetectorState("down", map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if e.Dirty() {
		t.Fatal("identical detector state made the engine dirty")
	}
}

func TestEngineAdoptionMarksArePersisted(t *testing.T) {
	e := NewEngine(State{})
	e.MarkForAdoption(KindCapacity, KindDown)
	if !e.Dirty() || !e.AdoptionDue(KindCapacity) || e.AdoptionDue(KindForecast) {
		t.Fatalf("marks after MarkForAdoption: dirty %v", e.Dirty())
	}
	restored := NewEngine(e.Snapshot())
	if !restored.AdoptionDue(KindCapacity) || !restored.AdoptionDue(KindDown) {
		t.Fatalf("restored marks = %v", restored.Snapshot().Adopt)
	}
	restored.ClearAdoption(KindCapacity)
	if !restored.Dirty() || restored.AdoptionDue(KindCapacity) {
		t.Fatal("ClearAdoption left the mark or did not mark the state dirty")
	}
	if got := NewEngine(restored.Snapshot()).Snapshot().Adopt; len(got) != 1 || got[0] != KindDown {
		t.Fatalf("marks after clearing = %v", got)
	}
}
