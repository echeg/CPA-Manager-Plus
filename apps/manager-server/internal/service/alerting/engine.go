package alerting

import (
	"encoding/json"
	"sort"
	"time"
)

// Alert kinds. A condition key starts with its kind.
const (
	KindDown           = "down"
	KindCapacity       = "capacity"
	KindForecast       = "forecast"
	KindFallback       = "fallback"
	KindCPAUnreachable = "cpa_unreachable"
)

// Severities. SeverityNone marks a condition that is observed but not firing:
// it never fires, and it lends its data to the resolve message of a firing
// key (for example "2 of 7 available" when a capacity alert recovers).
const (
	SeverityNone     = ""
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Transition types. Only these are ever sent.
const (
	TransitionFired       = "fired"
	TransitionEscalated   = "escalated"
	TransitionDeescalated = "deescalated"
	TransitionResolved    = "resolved"
)

const (
	// maxHistory caps the history ring.
	maxHistory = 50
	// pendingTTL is how long an unsent transition is retried before it is
	// marked failed in history.
	pendingTTL = 24 * time.Hour
	// maxPending bounds the delivery queue while the notifier is down; the
	// oldest entries are marked failed first.
	maxPending = 200
	// pendingDroppedError is recorded when maxPending evicts an entry.
	pendingDroppedError = "dropped: delivery queue full"
	// pendingExpiredError is recorded when an entry outlives pendingTTL
	// without a single delivery attempt.
	pendingExpiredError = "expired before delivery"
	// PendingSupersededError is recorded for the entries dropped because
	// alerts were turned off and on again.
	PendingSupersededError = "superseded: alerts were re-enabled"
	// PendingAlertsDisabledError is recorded for the entries dropped because
	// alerts were turned off in the settings.
	PendingAlertsDisabledError = "dropped: alerts were turned off"
	// PendingCPAChangedError is recorded for the entries dropped because the
	// CPA connection changed: they describe the previous CPA.
	PendingCPAChangedError = "superseded: the CPA connection changed"
	// PendingKindDisabledError is recorded for the entries dropped because
	// their alert kind was turned off.
	PendingKindDisabledError = "dropped: the alert kind was turned off"
	// PendingSettingsUnsavedError is recorded for the entries dropped
	// because a settings change of the previous run never reached the saved
	// state: it may have turned alerts or a kind off and on again.
	PendingSettingsUnsavedError = "superseded: a settings change was not saved with the alert state"
)

// AlertData is the payload of a condition. It is a flat, comparable struct so
// the engine can tell a data change from an unchanged tick, and every field is
// safe to persist and render: no secrets, no raw client keys, no FailBody.
type AlertData struct {
	Provider string `json:"provider,omitempty"`

	// down
	AuthIndex        string `json:"auth_index,omitempty"`
	Label            string `json:"label,omitempty"`
	FailureCount     int    `json:"failure_count,omitempty"`
	FirstFailureAtMS int64  `json:"first_failure_at_ms,omitempty"`
	LastStatusCode   int    `json:"last_status_code,omitempty"`
	LastFailSummary  string `json:"last_fail_summary,omitempty"`
	// CPAStatus is CPA's status of a credential it took out of rotation for
	// an auth failure, such as "unauthorized" or "tos_violation".
	CPAStatus string `json:"cpa_status,omitempty"`
	// Removed marks the resolve of a credential that a poll no longer lists
	// as an enabled subscription (disabled or deleted in CPA).
	Removed bool `json:"removed,omitempty"`

	// capacity
	Available     int   `json:"available,omitempty"`
	Total         int   `json:"total,omitempty"`
	NextResetAtMS int64 `json:"next_reset_at_ms,omitempty"`

	// forecast
	ETAAtMS          int64   `json:"eta_at_ms,omitempty"`
	RemainingPercent float64 `json:"remaining_percent,omitempty"`
	BurnPerHour      float64 `json:"burn_per_hour,omitempty"`
	HorizonHours     int     `json:"horizon_hours,omitempty"`

	// fallback
	Target       string `json:"target,omitempty"`
	RequestCount int    `json:"request_count,omitempty"`
	StartedAtMS  int64  `json:"started_at_ms,omitempty"`
	LastAtMS     int64  `json:"last_at_ms,omitempty"`

	// cpa_unreachable
	LastPollAtMS int64  `json:"last_poll_at_ms,omitempty"`
	LastError    string `json:"last_error,omitempty"`
}

// Condition is one detector verdict for one key.
type Condition struct {
	Key      string    `json:"key"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"`
	Data     AlertData `json:"data"`
	// Episode identifies one occurrence of the key; zero for kinds without
	// episodes. A firing key observed with another episode ended between two
	// evaluations and started again, so it resolves and fires anew.
	Episode int64 `json:"episode,omitempty"`
	// Replaced is the final data of the episode this one replaced, when the
	// detector kept it. A key still firing with that episode resolves with
	// it rather than with the data of its last evaluation.
	Replaced *EpisodeEnd `json:"replaced,omitempty"`
}

// EpisodeEnd is the final data of an ended episode.
type EpisodeEnd struct {
	Episode int64     `json:"episode"`
	Data    AlertData `json:"data"`
}

// Transition is a change of a condition that is worth a message.
type Transition struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Type string `json:"type"`
	// Severity is the new severity; for a resolve it is the severity the key
	// had while firing.
	Severity         string    `json:"severity"`
	PreviousSeverity string    `json:"previous_severity,omitempty"`
	AtMS             int64     `json:"at_ms"`
	FiredAtMS        int64     `json:"fired_at_ms"`
	Data             AlertData `json:"data"`
}

// FiringCondition is a key that is currently firing.
type FiringCondition struct {
	Key       string    `json:"key"`
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"`
	FiredAtMS int64     `json:"fired_at_ms"`
	Data      AlertData `json:"data"`
	// Episode is the Condition.Episode the key fired with.
	Episode int64 `json:"episode,omitempty"`
}

// PendingTransition is a transition queued for delivery. It is persisted
// before the first send attempt and removed after the notifier acks it.
type PendingTransition struct {
	ID          int64      `json:"id"`
	CreatedAtMS int64      `json:"created_at_ms"`
	Transition  Transition `json:"transition"`
	Attempts    int        `json:"attempts"`
	LastError   string     `json:"last_error,omitempty"`
}

// HistoryEntry records one transition and its delivery outcome. An entry
// with neither Sent nor Failed is still pending.
type HistoryEntry struct {
	ID         int64  `json:"id"`
	AtMS       int64  `json:"at_ms"`
	Key        string `json:"key"`
	Kind       string `json:"kind"`
	Severity   string `json:"severity"`
	Transition string `json:"transition"`
	Sent       bool   `json:"sent"`
	Failed     bool   `json:"failed,omitempty"`
	SendError  string `json:"send_error,omitempty"`
}

// State is the persisted engine state (`alerts_state_v1`).
type State struct {
	CPABaseURL string              `json:"cpa_base_url,omitempty"`
	Firing     []FiringCondition   `json:"firing"`
	Pending    []PendingTransition `json:"pending"`
	History    []HistoryEntry      `json:"history"`
	NextID     int64               `json:"next_id"`
	// Detectors holds opaque per-detector state ("down", "fallback"), each
	// serialised by its detector, and the events kept from another CPA
	// ("other_cpa"). It belongs to the CPA at CPABaseURL; both are set
	// together.
	Detectors map[string]json.RawMessage `json:"detectors,omitempty"`
	// Adopt lists the kinds whose next valid evaluation is adopted silently,
	// so a restart before that evaluation still adopts them.
	Adopt []string `json:"adopt,omitempty"`
	// SettingsRevision is the newest settings revision whose changes this
	// state reflects. A saved state older than the stored settings missed a
	// save that may have dropped its queue.
	SettingsRevision int64 `json:"settings_revision,omitempty"`
}

// Engine deduplicates conditions and turns them into transitions. It is not
// safe for concurrent use: the service guards it with its state mutex.
type Engine struct {
	cpaBaseURL string
	firing     map[string]FiringCondition
	pending    []PendingTransition
	history    []HistoryEntry
	nextID     int64
	detectors  map[string]json.RawMessage
	adopt      map[string]bool
	// settingsRevision is State.SettingsRevision.
	settingsRevision int64
	dirty            bool
}

// NewEngine restores an engine from a persisted state. The zero State gives
// an empty engine.
func NewEngine(state State) *Engine {
	e := &Engine{
		cpaBaseURL: state.CPABaseURL,
		firing:     make(map[string]FiringCondition, len(state.Firing)),
		nextID:     state.NextID,
		detectors:  make(map[string]json.RawMessage, len(state.Detectors)),
		adopt:      make(map[string]bool, len(state.Adopt)),

		settingsRevision: state.SettingsRevision,
	}
	for _, kind := range state.Adopt {
		if kind != "" {
			e.adopt[kind] = true
		}
	}
	for _, f := range state.Firing {
		if f.Key == "" || f.Severity == SeverityNone {
			continue
		}
		e.firing[f.Key] = f
	}
	for _, p := range state.Pending {
		e.pending = append(e.pending, p)
		if p.ID >= e.nextID {
			e.nextID = p.ID + 1
		}
	}
	sort.SliceStable(e.pending, func(i, j int) bool { return pendingLess(e.pending[i], e.pending[j]) })
	for _, h := range state.History {
		e.history = append(e.history, h)
		if h.ID >= e.nextID {
			e.nextID = h.ID + 1
		}
	}
	if len(e.history) > maxHistory {
		e.history = append([]HistoryEntry(nil), e.history[len(e.history)-maxHistory:]...)
	}
	for name, raw := range state.Detectors {
		e.detectors[name] = append(json.RawMessage(nil), raw...)
	}
	return e
}

// Apply reconciles the firing keys of one kind with the conditions a detector
// produced on this tick and returns the transitions in key order:
//   - a new key with a severity fires;
//   - a firing key that is missing, or present with SeverityNone, resolves;
//   - a firing key observed with another episode resolves with the final
//     data of its episode (Condition.Replaced) or else its last data, and
//     fires again with the new one;
//   - a severity change on a firing key escalates or de-escalates;
//   - an unchanged key gives nothing (its data is refreshed silently).
//
// Keys of other kinds are never touched, so a kind whose data is missing on a
// tick is simply not applied. Every transition is queued as pending and
// recorded in history.
func (e *Engine) Apply(now time.Time, kind string, conditions []Condition) []Transition {
	nowMS := now.UnixMilli()
	observed := normalizeConditions(kind, conditions)

	var transitions []Transition
	for _, key := range e.firingKeys(kind) {
		current := e.firing[key]
		cond, ok := observed[key]
		if ok && cond.Severity != SeverityNone {
			continue // handled below
		}
		data := current.Data
		if ok {
			data = endData(current, cond)
		}
		delete(e.firing, key)
		e.dirty = true
		transitions = append(transitions, Transition{
			Key:              key,
			Kind:             kind,
			Type:             TransitionResolved,
			Severity:         current.Severity,
			PreviousSeverity: current.Severity,
			AtMS:             nowMS,
			FiredAtMS:        current.FiredAtMS,
			Data:             data,
		})
	}

	for _, key := range sortedKeys(observed) {
		cond := observed[key]
		if cond.Severity == SeverityNone {
			continue
		}
		current, firing := e.firing[key]
		if firing && current.Episode != cond.Episode {
			// The previous episode ended unobserved: close it before the
			// new one fires, so neither its end nor its counts are lost.
			transitions = append(transitions, Transition{
				Key: key, Kind: kind, Type: TransitionResolved, Severity: current.Severity, PreviousSeverity: current.Severity,
				AtMS: nowMS, FiredAtMS: current.FiredAtMS, Data: endData(current, cond),
			})
			firing = false
		}
		if !firing {
			e.firing[key] = FiringCondition{Key: key, Kind: kind, Severity: cond.Severity, FiredAtMS: nowMS, Data: cond.Data, Episode: cond.Episode}
			e.dirty = true
			transitions = append(transitions, Transition{
				Key: key, Kind: kind, Type: TransitionFired, Severity: cond.Severity,
				AtMS: nowMS, FiredAtMS: nowMS, Data: cond.Data,
			})
			continue
		}
		if current.Severity == cond.Severity {
			if current.Data != cond.Data {
				current.Data = cond.Data
				e.firing[key] = current
				e.dirty = true
			}
			continue
		}
		transitionType := TransitionEscalated
		if severityRank(cond.Severity) < severityRank(current.Severity) {
			transitionType = TransitionDeescalated
		}
		previous := current.Severity
		current.Severity = cond.Severity
		current.Data = cond.Data
		e.firing[key] = current
		e.dirty = true
		transitions = append(transitions, Transition{
			Key: key, Kind: kind, Type: transitionType, Severity: cond.Severity, PreviousSeverity: previous,
			AtMS: nowMS, FiredAtMS: current.FiredAtMS, Data: cond.Data,
		})
	}

	sort.SliceStable(transitions, func(i, j int) bool { return transitions[i].Key < transitions[j].Key })
	for _, t := range transitions {
		e.enqueue(nowMS, t)
	}
	return transitions
}

// AdoptSilently makes the firing keys of one kind match the conditions
// without any transition, pending entry or history record. It is used on the
// first tick after enabling and on the first start without saved state, so a
// condition that was already true is not announced as new.
func (e *Engine) AdoptSilently(now time.Time, kind string, conditions []Condition) {
	nowMS := now.UnixMilli()
	observed := normalizeConditions(kind, conditions)
	for _, key := range e.firingKeys(kind) {
		if cond, ok := observed[key]; !ok || cond.Severity == SeverityNone {
			delete(e.firing, key)
			e.dirty = true
		}
	}
	for key, cond := range observed {
		if cond.Severity == SeverityNone {
			continue
		}
		next := FiringCondition{Key: key, Kind: kind, Severity: cond.Severity, FiredAtMS: nowMS, Data: cond.Data, Episode: cond.Episode}
		if current, ok := e.firing[key]; ok && current.Episode == cond.Episode {
			next.FiredAtMS = current.FiredAtMS
			if current == next {
				continue
			}
		}
		e.firing[key] = next
		e.dirty = true
	}
}

// MarkForAdoption marks kinds so their next valid evaluation is adopted
// silently. The marks are persisted with the state.
func (e *Engine) MarkForAdoption(kinds ...string) {
	for _, kind := range kinds {
		if kind == "" || e.adopt[kind] {
			continue
		}
		e.adopt[kind] = true
		e.dirty = true
	}
}

// AdoptionDue reports whether the next valid evaluation of kind is adopted
// silently.
func (e *Engine) AdoptionDue(kind string) bool { return e.adopt[kind] }

// ClearAdoption removes the adoption mark of kind once it was adopted.
func (e *Engine) ClearAdoption(kind string) {
	if !e.adopt[kind] {
		return
	}
	delete(e.adopt, kind)
	e.dirty = true
}

// SettingsRevision is the newest settings revision the state reflects.
func (e *Engine) SettingsRevision() int64 { return e.settingsRevision }

// SetSettingsRevision records the newest settings revision the state
// reflects.
func (e *Engine) SetSettingsRevision(revision int64) {
	if e.settingsRevision == revision {
		return
	}
	e.settingsRevision = revision
	e.dirty = true
}

// Pending returns the queued transitions, oldest first.
func (e *Engine) Pending() []PendingTransition {
	return append([]PendingTransition(nil), e.pending...)
}

// PendingCount is the number of queued transitions.
func (e *Engine) PendingCount() int { return len(e.pending) }

// MarkSent removes a delivered transition from the queue and records the
// success in history. A transition dropped from the queue while it was being
// sent (SupersedePending, the queue cap) was still delivered, so its history
// entry is marked sent too. Unknown ids are ignored.
func (e *Engine) MarkSent(id int64) {
	if index := e.pendingIndex(id); index >= 0 {
		e.pending = append(e.pending[:index], e.pending[index+1:]...)
		e.dirty = true
	}
	e.updateHistory(id, func(h *HistoryEntry) {
		if h.Sent && !h.Failed && h.SendError == "" {
			return
		}
		h.Sent = true
		h.Failed = false
		h.SendError = ""
		e.dirty = true
	})
}

// MarkFailed records a failed delivery attempt; the transition stays queued.
// History is left as pending: its send error is set only when the entry is
// given up (ExpirePending, the queue cap or SupersedePending), so a retried
// entry is never shown as failed. Unknown ids are ignored.
func (e *Engine) MarkFailed(id int64, sendError string) {
	index := e.pendingIndex(id)
	if index < 0 {
		return
	}
	e.pending[index].Attempts++
	e.pending[index].LastError = sendError
	e.dirty = true
}

// SupersedePending drops the queued transitions of kind, or every queued
// transition when kind is empty, and marks them failed in history with
// reason. The service calls it when what was queued no longer describes the
// state: alerts were enabled again or the CPA connection changed (both
// adopted silently), or the kind was turned off. It returns the number of
// dropped entries.
func (e *Engine) SupersedePending(kind string, reason string) int {
	n := 0
	for i := 0; i < len(e.pending); {
		if kind != "" && e.pending[i].Transition.Kind != kind {
			i++
			continue
		}
		e.dropPending(i, reason)
		n++
	}
	return n
}

// ExpirePending drops every queued transition older than 24 h, marks it
// failed in history and returns the dropped entries. The service calls it
// before a send round so a long outage does not deliver day-old news.
func (e *Engine) ExpirePending(now time.Time) []PendingTransition {
	cutoff := now.UnixMilli() - pendingTTL.Milliseconds()
	var expired []PendingTransition
	for i := 0; i < len(e.pending); {
		if e.pending[i].CreatedAtMS > cutoff {
			i++
			continue
		}
		reason := e.pending[i].LastError
		if reason == "" {
			reason = pendingExpiredError
		}
		expired = append(expired, e.pending[i])
		e.dropPending(i, reason)
	}
	return expired
}

// Firing returns the firing conditions in key order.
func (e *Engine) Firing() []FiringCondition {
	out := make([]FiringCondition, 0, len(e.firing))
	for _, key := range sortedKeys(e.firing) {
		out = append(out, e.firing[key])
	}
	return out
}

// IsFiring reports whether key is firing.
func (e *Engine) IsFiring(key string) bool {
	_, ok := e.firing[key]
	return ok
}

// History returns the history, oldest first.
func (e *Engine) History() []HistoryEntry {
	return append([]HistoryEntry(nil), e.history...)
}

// CPABaseURL is the CPA base URL the state belongs to.
func (e *Engine) CPABaseURL() string { return e.cpaBaseURL }

// SetCPABaseURL records the CPA base URL the state belongs to.
func (e *Engine) SetCPABaseURL(baseURL string) {
	if e.cpaBaseURL == baseURL {
		return
	}
	e.cpaBaseURL = baseURL
	e.dirty = true
}

// SetDetectorState stores a detector's serialised state under name.
func (e *Engine) SetDetectorState(name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if string(e.detectors[name]) == string(raw) {
		return nil
	}
	e.detectors[name] = raw
	e.dirty = true
	return nil
}

// ClearDetectorState removes the state stored under name.
func (e *Engine) ClearDetectorState(name string) {
	if _, ok := e.detectors[name]; !ok {
		return
	}
	delete(e.detectors, name)
	e.dirty = true
}

// DetectorState decodes the state stored under name into target; target is
// left untouched when there is none.
func (e *Engine) DetectorState(name string, target any) error {
	raw := e.detectors[name]
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, target)
}

// Dirty reports whether the state changed since the last ClearDirty.
func (e *Engine) Dirty() bool { return e.dirty }

// ClearDirty marks the state as persisted.
func (e *Engine) ClearDirty() { e.dirty = false }

// Snapshot returns a deep copy of the state for persistence and status.
func (e *Engine) Snapshot() State {
	state := State{
		CPABaseURL: e.cpaBaseURL,
		Firing:     e.Firing(),
		Pending:    e.Pending(),
		History:    e.History(),
		NextID:     e.nextID,
	}
	if state.Pending == nil {
		state.Pending = []PendingTransition{}
	}
	if state.History == nil {
		state.History = []HistoryEntry{}
	}
	if len(e.detectors) > 0 {
		state.Detectors = make(map[string]json.RawMessage, len(e.detectors))
		for name, raw := range e.detectors {
			state.Detectors[name] = append(json.RawMessage(nil), raw...)
		}
	}
	if len(e.adopt) > 0 {
		state.Adopt = sortedKeys(e.adopt)
	}
	state.SettingsRevision = e.settingsRevision
	return state
}

// endData is the data a firing key resolves with when cond was observed for
// it: cond's own for the same episode, else the final data of the replaced
// episode the key fired with, else the data of the key's last evaluation.
func endData(current FiringCondition, cond Condition) AlertData {
	if cond.Episode == current.Episode {
		return cond.Data
	}
	if cond.Replaced != nil && cond.Replaced.Episode == current.Episode {
		return cond.Replaced.Data
	}
	return current.Data
}

func (e *Engine) enqueue(nowMS int64, t Transition) {
	id := e.nextID
	e.nextID++
	e.pending = append(e.pending, PendingTransition{ID: id, CreatedAtMS: nowMS, Transition: t})
	e.history = append(e.history, HistoryEntry{
		ID: id, AtMS: nowMS, Key: t.Key, Kind: t.Kind, Severity: t.Severity, Transition: t.Type,
	})
	if len(e.history) > maxHistory {
		e.history = append([]HistoryEntry(nil), e.history[len(e.history)-maxHistory:]...)
	}
	for len(e.pending) > maxPending {
		e.dropPending(0, pendingDroppedError)
	}
	e.dirty = true
}

func (e *Engine) dropPending(index int, reason string) {
	id := e.pending[index].ID
	e.pending = append(e.pending[:index], e.pending[index+1:]...)
	e.updateHistory(id, func(h *HistoryEntry) {
		h.Sent = false
		h.Failed = true
		h.SendError = reason
	})
	e.dirty = true
}

func (e *Engine) pendingIndex(id int64) int {
	for i := range e.pending {
		if e.pending[i].ID == id {
			return i
		}
	}
	return -1
}

func (e *Engine) updateHistory(id int64, update func(*HistoryEntry)) {
	for i := len(e.history) - 1; i >= 0; i-- {
		if e.history[i].ID == id {
			update(&e.history[i])
			return
		}
	}
}

func (e *Engine) firingKeys(kind string) []string {
	var keys []string
	for key, f := range e.firing {
		if f.Kind == kind {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// normalizeConditions keeps the conditions of kind, keyed by key; a later
// duplicate wins.
func normalizeConditions(kind string, conditions []Condition) map[string]Condition {
	out := make(map[string]Condition, len(conditions))
	for _, c := range conditions {
		if c.Key == "" {
			continue
		}
		if c.Kind == "" {
			c.Kind = kind
		}
		if c.Kind != kind {
			continue
		}
		out[c.Key] = c
	}
	return out
}

func severityRank(severity string) int {
	switch severity {
	case SeverityCritical:
		return 3
	case SeverityWarning:
		return 2
	default:
		return 0
	}
}

func pendingLess(a, b PendingTransition) bool {
	if a.CreatedAtMS != b.CreatedAtMS {
		return a.CreatedAtMS < b.CreatedAtMS
	}
	return a.ID < b.ID
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
