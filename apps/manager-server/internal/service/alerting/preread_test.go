package alerting

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func TestPreReadBufferKeepsReplayableEventsOnly(t *testing.T) {
	var b preReadBuffer
	b.add(serviceT0, 0, "", 0, []usage.Event{
		{Provider: "gemini", AuthType: AuthTypeOAuth, AuthIndex: "g"},
		{Provider: ProviderClaude, AuthType: AuthTypeOAuth},
		{Provider: ProviderClaude, AuthType: AuthTypeOAuth, AuthIndex: "a", Failed: true, FailStatusCode: http.StatusBadGateway},
		{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "x", RequestedModel: "claude-opus-4-1"},
		{Provider: ProviderClaude, AuthType: AuthTypeAPIKey, AuthIndex: "k"},
	})
	// The API-key event is left out: the replay runs before the first
	// routing poll, so the fallback detector would ignore it.
	if len(b.events) != 2 {
		t.Fatalf("kept %d events, want the subscription and Claude-on-Codex ones: %+v", len(b.events), b.events)
	}
	if got := b.events[0].event(); got.AuthIndex != "a" || !got.Failed || got.FailStatusCode != http.StatusBadGateway {
		t.Fatalf("rebuilt event = %+v", got)
	}
}

func TestPreReadBufferDropsTheOldestPastItsBound(t *testing.T) {
	captureLogs(t)
	var b preReadBuffer
	events := make([]usage.Event, maxPreReadEvents+1)
	for i := range events {
		events[i] = usage.Event{Provider: ProviderClaude, AuthType: AuthTypeOAuth, AuthIndex: "a", TimestampMS: int64(i)}
	}
	b.add(serviceT0, 0, "", 0, events)
	if want := maxPreReadEvents - maxPreReadEvents/4 + 1; len(b.events) != want {
		t.Fatalf("kept %d events, want %d", len(b.events), want)
	}
	if first, last := b.events[0].timestampMS, b.events[len(b.events)-1].timestampMS; first != maxPreReadEvents/4 || last != maxPreReadEvents {
		t.Fatalf("kept events %d..%d, want the newest", first, last)
	}
}

func TestPreReadBufferReplaysWithConsumeTimes(t *testing.T) {
	var b preReadBuffer
	settings := defaultSettings()
	// The second request is consumed after the quiet window of the first:
	// replayed at its own consume time, it opens a new episode.
	b.add(serviceT0, 0, "", 0, []usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "x",
		RequestedModel: "claude-opus-4-1", TimestampMS: serviceT0.UnixMilli()}})
	second := serviceT0.Add(20 * time.Minute)
	b.add(second, 0, "", 0, []usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "x",
		RequestedModel: "claude-opus-4-1", TimestampMS: second.UnixMilli()}})
	down, fallback := NewDownDetector(DownState{}), NewFallbackDetector(FallbackState{})
	b.replay(down, fallback, fallbackQuiet(settings))
	if len(b.events) != 0 {
		t.Fatalf("replay left %d events", len(b.events))
	}
	conditions := fallback.Conditions(second, settings)
	if len(conditions) != 1 || conditions[0].Episode != second.UnixMilli() || conditions[0].Data.RequestCount != 1 {
		t.Fatalf("fallback after the replay = %+v", conditions)
	}
}

func TestPreReadBufferAPIKeyTrafficDoesNotPushOutASuccess(t *testing.T) {
	var b preReadBuffer
	b.add(serviceT0, 0, "", 0, []usage.Event{{Provider: ProviderClaude, AuthType: AuthTypeOAuth, AuthIndex: "a"}})
	flood := make([]usage.Event, maxPreReadEvents)
	for i := range flood {
		flood[i] = usage.Event{Provider: ProviderClaude, AuthType: AuthTypeAPIKey, AuthIndex: "k"}
	}
	b.add(serviceT0, 0, "", 0, flood)
	if len(b.events) != 1 || b.events[0].authIndex != "a" {
		t.Fatalf("kept %d events, want the subscription success only", len(b.events))
	}
}

func TestPreReadBufferReplaysWithTheQuietWindowInForce(t *testing.T) {
	request := func(at time.Time) []usage.Event {
		return []usage.Event{{Provider: ProviderCodex, AuthType: AuthTypeOAuth, AuthIndex: "x",
			RequestedModel: "claude-opus-4-1", TimestampMS: at.UnixMilli()}}
	}
	saved := FallbackState{Episodes: map[string]fallbackEpisode{ProviderClaude: {Target: codexFallbackTarget,
		RequestCount: 1, StartedAtMS: serviceT0.UnixMilli(), LastAtMS: serviceT0.UnixMilli(), OpenedAtMS: serviceT0.UnixMilli()}}}
	consumed := serviceT0.Add(3 * time.Minute)

	// Consumed under a 15-minute window, the request joins the saved
	// episode, though a 2-minute one is in force at the replay.
	var b preReadBuffer
	b.add(consumed, 15*time.Minute, "", 0, request(consumed))
	fallback := NewFallbackDetector(saved)
	b.replay(NewDownDetector(DownState{}), fallback, 2*time.Minute)
	if got := fallback.State().Episodes[ProviderClaude]; got.OpenedAtMS != serviceT0.UnixMilli() || got.RequestCount != 2 {
		t.Fatalf("episode = %+v, want the saved one with both requests", got)
	}

	// Consumed while no settings were known, it uses the replay's window.
	b.add(consumed, 0, "", 0, request(consumed))
	fallback = NewFallbackDetector(saved)
	b.replay(NewDownDetector(DownState{}), fallback, 2*time.Minute)
	if got := fallback.State().Episodes[ProviderClaude]; got.OpenedAtMS != consumed.UnixMilli() || got.RequestCount != 1 {
		t.Fatalf("episode = %+v, want a new one under the replay's window", got)
	}
}

func TestPreReadBufferPersistsItsEvents(t *testing.T) {
	var b preReadBuffer
	b.add(serviceT0, 15*time.Minute, "http://new", 7, []usage.Event{{Provider: ProviderClaude, AuthType: AuthTypeOAuth,
		AuthIndex: "a", APIKeyHash: "hash", RequestedModel: "claude-opus-4-1", AuthLabelSnapshot: "Label a",
		AccountSnapshot: "a@example.com", FailSummary: "upstream said no", FailStatusCode: http.StatusBadGateway,
		Failed: true, TimestampMS: 5}})
	raw, err := json.Marshal(b.persisted())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var saved []keptEvent
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// The intake sequence number restarts with the process: a restored event
	// is older than any round's mark.
	want := b.events[0]
	want.seq = 0
	if restored := restoreKept(saved); restored == nil || len(restored.events) != 1 || restored.events[0] != want {
		t.Fatalf("restored = %+v, want %+v", restored, want)
	}
	if restoreKept(nil) != nil || (*preReadBuffer)(nil).persisted() != nil {
		t.Fatal("an empty buffer must persist and restore as nothing")
	}
}

func TestJoinBuffersKeepsTheNewestPastTheBound(t *testing.T) {
	captureLogs(t)
	older, newer := &preReadBuffer{}, &preReadBuffer{}
	event := func(ts int) []usage.Event {
		return []usage.Event{{Provider: ProviderClaude, AuthType: AuthTypeOAuth, AuthIndex: "a", TimestampMS: int64(ts)}}
	}
	older.add(serviceT0, 0, "", 0, event(1))
	for i := 0; i < maxPreReadEvents; i++ {
		newer.add(serviceT0, 0, "", 0, event(i+2))
	}
	joined := joinBuffers(older, newer)
	if len(joined.events) != maxPreReadEvents || joined.events[0].timestampMS != 2 {
		t.Fatalf("joined %d events from %d, want the newest %d", len(joined.events), joined.events[0].timestampMS, maxPreReadEvents)
	}
	if joinBuffers(nil, nil) != nil || joinBuffers(older, nil) != older || joinBuffers(nil, newer) != newer {
		t.Fatal("joining with nothing must return the other buffer")
	}
}

func TestPreReadBufferSeparatesAnotherCPAsEvents(t *testing.T) {
	failure := func(authIndex string) []usage.Event {
		return []usage.Event{{Provider: ProviderClaude, AuthType: AuthTypeOAuth, AuthIndex: authIndex,
			Failed: true, FailStatusCode: http.StatusBadGateway}}
	}
	var b preReadBuffer
	b.add(serviceT0, 0, "", 1, failure("unknown"))
	b.add(serviceT0, 0, "http://old", 2, failure("old"))
	b.add(serviceT0, 0, "http://new", 3, failure("new"))
	b.add(serviceT0, time.Minute, "http://third", 4, failure("third"))

	// Without a known CPA nothing is another CPA's.
	if (&preReadBuffer{events: append([]preReadEvent(nil), b.events...)}).takeOtherThan("", 0) != nil {
		t.Fatal("takeOtherThan without a known CPA moved events")
	}
	others := b.takeOtherThan("http://old", 15*time.Minute)
	if others == nil || len(others.events) != 2 || others.events[0].authIndex != "new" || others.events[1].authIndex != "third" {
		t.Fatalf("other CPAs' events = %+v", others)
	}
	if others.events[0].quiet != 15*time.Minute || others.events[1].quiet != time.Minute {
		t.Fatalf("quiet windows = %v, %v; want the unknown one resolved and the known one kept",
			others.events[0].quiet, others.events[1].quiet)
	}
	if len(b.events) != 2 || b.events[0].authIndex != "unknown" || b.events[1].authIndex != "old" {
		t.Fatalf("events left = %+v, want the unknown and the old CPA's", b.events)
	}
	if b.takeOtherThan("http://old", 0) != nil {
		t.Fatal("takeOtherThan without other CPAs' events must return nil")
	}

	// A round that resolved the new CPA replays its events; the third CPA's
	// event was consumed before the round resolved, so it is dropped.
	down := NewDownDetector(DownState{})
	if kept := others.settle("http://new", 4, down, NewFallbackDetector(FallbackState{}), 0); kept != nil {
		t.Fatalf("kept after settling = %+v, want none", kept.events)
	}
	if got := down.State().Credentials; len(got) != 1 || got["new"].Failures != 1 {
		t.Fatalf("replayed down state = %+v, want the new CPA's failure only", got)
	}

	// One consumed after the round resolved stays for the next round.
	var later preReadBuffer
	later.add(serviceT0, 0, "http://third", 4, failure("before"))
	later.add(serviceT0, 0, "http://third", 5, failure("after"))
	down = NewDownDetector(DownState{})
	kept := later.settle("http://old", 4, down, NewFallbackDetector(FallbackState{}), 0)
	if kept == nil || len(kept.events) != 1 || kept.events[0].authIndex != "after" {
		t.Fatalf("kept after settling = %+v, want the event consumed after the mark", kept)
	}
	if got := down.State().Credentials; len(got) != 0 {
		t.Fatalf("down state = %+v, want nothing replayed", got)
	}
}
