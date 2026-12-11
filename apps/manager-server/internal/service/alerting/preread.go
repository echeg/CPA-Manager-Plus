package alerting

import (
	"log"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// maxPreReadEvents bounds the detector events a buffer keeps for a later
	// replay. Past it the oldest are dropped: the replay then misses them.
	maxPreReadEvents = 10000
	// otherCPAStateName is the name the events kept from another CPA are
	// saved under in State.Detectors.
	otherCPAStateName = "other_cpa"
)

// preReadEvent is the part of a usage event the down and fallback detectors
// read, kept with the time it was consumed for a later replay.
type preReadEvent struct {
	consumedAtMS int64
	// quiet is the fallback quiet window in force when the event was
	// consumed; zero when no settings were known then.
	quiet time.Duration
	// source is the normalised base URL of the CPA the collector consumed
	// the event from; "" when unknown.
	source string
	// seq is the intake sequence number of the batch the event came in.
	seq               uint64
	timestampMS       int64
	provider          string
	authType          string
	authIndex         string
	apiKeyHash        string
	requestedModel    string
	authLabelSnapshot string
	accountSnapshot   string
	failSummary       string
	failStatusCode    int
	failed            bool
}

// event rebuilds the usage event the detectors observe.
func (e *preReadEvent) event() usage.Event {
	return usage.Event{
		TimestampMS:       e.timestampMS,
		Provider:          e.provider,
		AuthType:          e.authType,
		AuthIndex:         e.authIndex,
		APIKeyHash:        e.apiKeyHash,
		RequestedModel:    e.requestedModel,
		AuthLabelSnapshot: e.authLabelSnapshot,
		AccountSnapshot:   e.accountSnapshot,
		FailSummary:       e.failSummary,
		FailStatusCode:    e.failStatusCode,
		Failed:            e.failed,
	}
}

// preReadBuffer keeps detector events for a later replay, oldest first: those
// consumed before the saved state was read, and those consumed from another
// CPA than the one the detector state belongs to (the collector switched
// before the round that resets the detectors). Merging detectors fed without
// the saved state would lose what the saved state changes about each event (a
// stale failure, an episode the saved one continues); replaying the events in
// consumed order, each with its consume time and the quiet window in force
// then, after the restore or the reset is exactly what observing them then
// would have done.
type preReadBuffer struct {
	events []preReadEvent
	// dropped is set once the oldest events were dropped, so the log line
	// appears once.
	dropped bool
}

// add keeps the events either detector uses at replay; quiet is the fallback
// quiet window in force now, zero when no settings are known, source the
// normalised base URL of the CPA they were consumed from, "" when unknown,
// and seq the intake sequence number of their batch.
func (b *preReadBuffer) add(now time.Time, quiet time.Duration, source string, seq uint64, events []usage.Event) {
	nowMS := now.UnixMilli()
	for i := range events {
		event := &events[i]
		if !replayable(event) {
			continue
		}
		if len(b.events) >= maxPreReadEvents {
			// Drop the oldest quarter at once, so a long wait does not copy
			// the buffer on every event.
			n := copy(b.events, b.events[maxPreReadEvents/4:])
			b.events = b.events[:n]
			if !b.dropped {
				b.dropped = true
				log.Printf("[alerts] more than %d usage events were kept for a later replay; the oldest are left out", maxPreReadEvents)
			}
		}
		b.events = append(b.events, preReadEvent{
			consumedAtMS:      nowMS,
			quiet:             quiet,
			source:            source,
			seq:               seq,
			timestampMS:       event.TimestampMS,
			provider:          event.Provider,
			authType:          event.AuthType,
			authIndex:         event.AuthIndex,
			apiKeyHash:        event.APIKeyHash,
			requestedModel:    event.RequestedModel,
			authLabelSnapshot: event.AuthLabelSnapshot,
			accountSnapshot:   event.AccountSnapshot,
			failSummary:       truncateRunes(strings.TrimSpace(event.FailSummary), maxFailSummaryRunes),
			failStatusCode:    event.FailStatusCode,
			failed:            event.Failed,
		})
	}
}

// replayable reports whether a detector uses event at replay: a subscription
// event (down) or a Claude request served by Codex (fallback). API-key events
// are not: the replay runs before the first routing poll (routing is never
// persisted, and no poll runs until the state is read), and the fallback
// detector ignores them without routing. Kept, they could push the events
// that matter out of the bounded buffer.
func replayable(event *usage.Event) bool {
	if _, ok := subscriptionProvider(event); ok {
		return true
	}
	_, claudeOnCodex, ok := fallbackCandidate(event)
	return ok && claudeOnCodex
}

// replay feeds the kept events to the detectors in consumed order, each with
// the time it was consumed and the quiet window in force then, and empties
// the buffer. Events consumed while no settings were known use quiet, the
// window of the settings the state was read with.
func (b *preReadBuffer) replay(down *DownDetector, fallback *FallbackDetector, quiet time.Duration) {
	batch := make([]usage.Event, 1)
	for i := range b.events {
		kept := &b.events[i]
		eventQuiet := kept.quiet
		if eventQuiet <= 0 {
			eventQuiet = quiet
		}
		batch[0] = kept.event()
		down.Observe(batch)
		fallback.observe(time.UnixMilli(kept.consumedAtMS), eventQuiet, batch)
	}
	b.events = nil
}

// keptEvent is the saved form of a kept event. The events kept from another
// CPA are saved with the detector state, so an orderly restart does not lose
// them: the collector never sends them again. The intake sequence number is
// not saved; it restarts with the process.
type keptEvent struct {
	ConsumedAtMS      int64  `json:"consumed_at_ms"`
	QuietMS           int64  `json:"quiet_ms,omitempty"`
	Source            string `json:"source,omitempty"`
	TimestampMS       int64  `json:"timestamp_ms"`
	Provider          string `json:"provider,omitempty"`
	AuthType          string `json:"auth_type,omitempty"`
	AuthIndex         string `json:"auth_index,omitempty"`
	APIKeyHash        string `json:"api_key_hash,omitempty"`
	RequestedModel    string `json:"requested_model,omitempty"`
	AuthLabelSnapshot string `json:"auth_label,omitempty"`
	AccountSnapshot   string `json:"account,omitempty"`
	FailSummary       string `json:"fail_summary,omitempty"`
	FailStatusCode    int    `json:"fail_status_code,omitempty"`
	Failed            bool   `json:"failed,omitempty"`
}

// persisted returns the saved form of the kept events; nil when there are
// none.
func (b *preReadBuffer) persisted() []keptEvent {
	if b == nil || len(b.events) == 0 {
		return nil
	}
	out := make([]keptEvent, 0, len(b.events))
	for i := range b.events {
		e := &b.events[i]
		out = append(out, keptEvent{
			ConsumedAtMS:      e.consumedAtMS,
			QuietMS:           e.quiet.Milliseconds(),
			Source:            e.source,
			TimestampMS:       e.timestampMS,
			Provider:          e.provider,
			AuthType:          e.authType,
			AuthIndex:         e.authIndex,
			APIKeyHash:        e.apiKeyHash,
			RequestedModel:    e.requestedModel,
			AuthLabelSnapshot: e.authLabelSnapshot,
			AccountSnapshot:   e.accountSnapshot,
			FailSummary:       e.failSummary,
			FailStatusCode:    e.failStatusCode,
			Failed:            e.failed,
		})
	}
	return out
}

// restoreKept rebuilds the saved kept events, oldest first; nil when there
// are none. Their sequence number is 0, older than any round's mark: a round
// that does not resolve their CPA drops them (settle).
func restoreKept(saved []keptEvent) *preReadBuffer {
	if len(saved) == 0 {
		return nil
	}
	if over := len(saved) - maxPreReadEvents; over > 0 {
		saved = saved[over:]
	}
	b := &preReadBuffer{events: make([]preReadEvent, 0, len(saved))}
	for _, k := range saved {
		b.events = append(b.events, preReadEvent{
			consumedAtMS:      k.ConsumedAtMS,
			quiet:             time.Duration(k.QuietMS) * time.Millisecond,
			source:            k.Source,
			timestampMS:       k.TimestampMS,
			provider:          k.Provider,
			authType:          k.AuthType,
			authIndex:         k.AuthIndex,
			apiKeyHash:        k.APIKeyHash,
			requestedModel:    k.RequestedModel,
			authLabelSnapshot: k.AuthLabelSnapshot,
			accountSnapshot:   k.AccountSnapshot,
			failSummary:       truncateRunes(strings.TrimSpace(k.FailSummary), maxFailSummaryRunes),
			failStatusCode:    k.FailStatusCode,
			failed:            k.Failed,
		})
	}
	return b
}

// joinBuffers appends the events of next, kept after those of first, and
// returns the joined buffer; nil when both are nil. Past maxPreReadEvents the
// oldest are dropped.
func joinBuffers(first, next *preReadBuffer) *preReadBuffer {
	switch {
	case first == nil:
		return next
	case next == nil:
		return first
	}
	first.events = append(first.events, next.events...)
	if over := len(first.events) - maxPreReadEvents; over > 0 {
		first.events = append([]preReadEvent(nil), first.events[over:]...)
	}
	first.dropped = first.dropped || next.dropped
	return first
}

// lastSource is the CPA of the newest kept event whose CPA is known, "" when
// none is.
func (b *preReadBuffer) lastSource() string {
	for i := len(b.events) - 1; i >= 0; i-- {
		if b.events[i].source != "" {
			return b.events[i].source
		}
	}
	return ""
}

// fromAnotherCPA reports whether an event consumed from the CPA at source
// belongs to another CPA than the detector state's at baseURL. With either
// unknown ("") it is taken for the detector state's own.
func fromAnotherCPA(source, baseURL string) bool {
	return source != "" && baseURL != "" && source != baseURL
}

// takeOtherThan moves the kept events of another CPA than baseURL (see
// fromAnotherCPA) into a new buffer, in order, an unknown quiet window
// resolved to quiet, and returns it; nil when there are none.
func (b *preReadBuffer) takeOtherThan(baseURL string, quiet time.Duration) *preReadBuffer {
	var out *preReadBuffer
	own := b.events[:0]
	for _, kept := range b.events {
		if !fromAnotherCPA(kept.source, baseURL) {
			own = append(own, kept)
			continue
		}
		if kept.quiet <= 0 {
			kept.quiet = quiet
		}
		if out == nil {
			out = &preReadBuffer{}
		}
		out.events = append(out.events, kept)
	}
	b.events = own
	return out
}

// settle handles the kept events of other CPAs once a round resolved the
// connection to baseURL; mark is the intake sequence number the round read
// before resolving it. The events of baseURL are replayed into the detectors
// (reset when the round switched to it), each with its consume time and the
// quiet window in force then (quiet when none was known). The other events
// consumed after mark stay: the collector may already follow a connection
// this round did not resolve yet, and the next round handles them. The rest
// are dropped. It returns the buffer to keep, nil when it is empty.
func (b *preReadBuffer) settle(baseURL string, mark uint64, down *DownDetector, fallback *FallbackDetector, quiet time.Duration) *preReadBuffer {
	var replay preReadBuffer
	kept := b.events[:0]
	for _, event := range b.events {
		switch {
		case event.source == baseURL:
			replay.events = append(replay.events, event)
		case event.seq > mark:
			kept = append(kept, event)
		}
	}
	replay.replay(down, fallback, quiet)
	b.events = kept
	if len(kept) == 0 {
		return nil
	}
	return b
}
