package usageexport

import (
	"context"
	"encoding/json"
	"log"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// Run triggers recorded in the status.
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
)

// RunSummary describes the last finished run. The first_*_bucket values name
// the hour to pass as `from` in a manual run; first_skipped_bucket is the
// oldest hour a capped catch-up left unsent that the receiver still accepted.
type RunSummary struct {
	Trigger               string  `json:"trigger"`
	Hours                 int     `json:"hours"`
	RowsSent              int     `json:"rows_sent"`
	RowsChanged           int64   `json:"rows_changed"`
	SkippedKeys           int     `json:"skipped_keys"`
	InvalidRows           int     `json:"invalid_rows"`
	FirstInvalidBucket    *string `json:"first_invalid_bucket"`
	IncompleteHours       int     `json:"incomplete_hours"`
	FirstIncompleteBucket *string `json:"first_incomplete_bucket"`
	FirstSkippedBucket    *string `json:"first_skipped_bucket"`
	// ExpiredHours counts hours with usage of a client key that became older
	// than the receiver accepts (400 days) while the run was still reading or
	// sending them, and were therefore not sent, or not completely. They can
	// no longer be sent.
	ExpiredHours int `json:"expired_hours"`
}

// dropAgedStarts removes the warning hours the receiver no longer accepts at
// now: offered as a manual start, they would be refused. The counts stay, and
// backfill_from keeps naming the oldest skipped hour that can still be sent.
func (r *RunSummary) dropAgedStarts(now time.Time) {
	if r == nil {
		return
	}
	earliest := earliestAcceptedHour(now)
	for _, start := range []**string{&r.FirstInvalidBucket, &r.FirstIncompleteBucket, &r.FirstSkippedBucket} {
		if *start == nil {
			continue
		}
		if hour, ok := parseHourBucket(**start); ok && hour.Before(earliest) {
			*start = nil
		}
	}
}

// Alias sync outcomes recorded in AliasSyncStatus.Outcome.
const (
	AliasOutcomeOK      = "ok"
	AliasOutcomeStale   = "stale"
	AliasOutcomeWarning = "warning"
	AliasOutcomeSkipped = "skipped"
)

// AliasSyncStatus is the outcome of the last alias sync. It carries counts and
// a fixed code only, never an alias, a key hash or the receiver's error text.
// ReceiverBaseURL and Source name where the snapshot went, so a result of a
// receiver that is no longer configured is never shown for the current one.
type AliasSyncStatus struct {
	// Outcome is ok, stale, warning or skipped.
	Outcome string `json:"outcome"`
	// Code explains a warning or a skipped sync; empty otherwise.
	Code     string    `json:"code"`
	At       time.Time `json:"at"`
	Sent     int       `json:"sent"`
	Filtered int       `json:"filtered"`
	Stored   int64     `json:"stored"`
	Removed  int64     `json:"removed"`
	Rejected int64     `json:"rejected"`
	// ReceiverBaseURL is the normalized base URL the snapshot was sent to.
	ReceiverBaseURL string `json:"receiver_base_url"`
	Source          string `json:"source"`
}

// receiverSettings returns the receiver identity the alias result belongs to,
// in the form sameReceiver compares.
func (a *AliasSyncStatus) receiverSettings() appmodel.UsageExportSettings {
	return appmodel.UsageExportSettings{ReceiverBaseURL: a.ReceiverBaseURL, Source: a.Source}
}

// storedState is the persisted part of the status, written once per run.
type storedState struct {
	LastFinishedAt *time.Time  `json:"last_finished_at"`
	LastSuccessAt  *time.Time  `json:"last_success_at"`
	LastError      string      `json:"last_error"`
	LastRun        *RunSummary `json:"last_run"`
	// BackfillFrom is the oldest hour a capped catch-up left unsent. A capped
	// run moves the receiver's cursor past the gap, so the next run's
	// last_run no longer names it; this value outlives later runs and is
	// cleared only by a successful manual run that starts at or before it.
	// It is never older than the receiver accepts: see BackfillExpired.
	BackfillFrom *string `json:"backfill_from"`
	// BackfillUntil is the first hour after the gap, the first hour the
	// capped run that left it did send; with several gaps, the end of the
	// newest. A successful manual run that starts inside the gap sent its
	// tail and moves it back to its start hour. Once it is older than the
	// receiver accepts, the whole gap is lost and the backfill is dropped.
	// Nil when unknown.
	BackfillUntil *string `json:"backfill_until"`
	// BackfillExpired reports that the gap began before BackfillFrom, at
	// hours the receiver now refuses as 400 days old or older. Those hours
	// can no longer be sent; BackfillFrom names the oldest one that still
	// can. Cleared together with BackfillFrom.
	BackfillExpired bool `json:"backfill_expired"`
	// AliasSync is the last alias sync's outcome; nil until one ran. It is
	// independent of the usage fields above: an alias result never changes
	// them, and the usage outcome never changes it.
	AliasSync *AliasSyncStatus `json:"alias_sync"`
	// AdminKeyFingerprints remember the key hashes the alias sync found to
	// be the admin key's (aliasSnapshot.AdminKeyHashes), so they stay unsent
	// after the key leaves CPA's client list. Each is a salted fingerprint
	// (newAdminKeyFingerprint), never the hash itself; a reset of the admin
	// key keeps them. The one of the Management Key or the service key is
	// sealed with the data key (newFingerprints). Status never returns them.
	AdminKeyFingerprints []string `json:"admin_key_fingerprints,omitempty"`
}

// backfillGap is a range of hours a capped catch-up left unsent.
type backfillGap struct {
	// from is the oldest hour still to send.
	from time.Time
	// until is the first hour after the gap; nil when unknown.
	until *time.Time
	// expired reports that hours before from were lost to the receiver's
	// 400-day limit.
	expired bool
}

// pendingBackfill reads the stored gap as of now: hours the receiver no longer
// accepts are cut off its front and reported as expired. It returns nil when
// nothing is left to send: no gap, a stored value that is not an hour, or a
// gap whose every hour is now older than the receiver accepts, which lost
// reports.
func pendingBackfill(state storedState, now time.Time) (gap *backfillGap, lost bool) {
	if state.BackfillFrom == nil {
		return nil, false
	}
	from, ok := parseHourBucket(*state.BackfillFrom)
	if !ok {
		return nil, false
	}
	stored := backfillGap{from: from, expired: state.BackfillExpired}
	if state.BackfillUntil != nil {
		if until, ok := parseHourBucket(*state.BackfillUntil); ok {
			stored.until = &until
		}
	}
	return clampGap(stored, now)
}

// clampGap cuts the hours the receiver no longer accepts at now off the front
// of gap. It returns nil, true when that leaves no hour of the gap.
func clampGap(gap backfillGap, now time.Time) (*backfillGap, bool) {
	earliest := earliestAcceptedHour(now)
	if !gap.from.Before(earliest) {
		return &gap, false
	}
	if gap.until != nil && !gap.until.After(earliest) {
		return nil, true
	}
	gap.from, gap.expired = earliest, true
	return &gap, false
}

// nextBackfill returns the pending gap after a run. sentFrom is the start hour
// of a successful manual run to the receiver still configured; one at or
// before the pending gap sent it, and one inside it sent its tail, so the gap
// then ends at sentFrom. A capped run's newGap is merged in, keeping the
// oldest start and the newest end, so one manual run from the start sends
// every gap. lost reports a pending gap that was dropped because every hour of
// it is now older than the receiver accepts.
func nextBackfill(state storedState, newGap *backfillGap, sentFrom *time.Time, now time.Time) (gap *backfillGap, lost bool) {
	pending, lost := pendingBackfill(state, now)
	if pending != nil && sentFrom != nil {
		switch {
		case !sentFrom.After(pending.from):
			pending = nil
		case pending.until == nil || sentFrom.Before(*pending.until):
			until := *sentFrom
			pending.until = &until
		}
	}
	var added *backfillGap
	if newGap != nil {
		added, _ = clampGap(*newGap, now)
	}
	switch {
	case added == nil:
		return pending, lost
	case pending == nil:
		return added, lost
	}
	merged := *pending
	if added.from.Before(merged.from) {
		merged.from = added.from
	}
	merged.expired = pending.expired || added.expired
	if pending.until == nil || added.until == nil {
		merged.until = nil
	} else if added.until.After(*pending.until) {
		merged.until = added.until
	}
	return &merged, lost
}

// setBackfill stores gap, or clears the backfill when gap is nil.
func (st *storedState) setBackfill(gap *backfillGap) {
	st.BackfillFrom, st.BackfillUntil, st.BackfillExpired = nil, nil, false
	if gap == nil {
		return
	}
	st.BackfillFrom = bucketRef(gap.from)
	if gap.until != nil {
		st.BackfillUntil = bucketRef(*gap.until)
	}
	st.BackfillExpired = gap.expired
}

// applyBackfill updates the stored gap after a run (see nextBackfill) and logs
// hours that became unsendable on the way.
func (st *storedState) applyBackfill(newGap *backfillGap, sentFrom *time.Time, now time.Time) {
	before := *st
	gap, lost := nextBackfill(before, newGap, sentFrom, now)
	st.setBackfill(gap)
	if lost {
		log.Printf("[usage-export] every hour from %s to before %s that the catch-up left unsent is now older than the receiver accepts (400 days); the hours are lost and the backfill notice is dropped",
			bucketOrNone(before.BackfillFrom), bucketOrNone(before.BackfillUntil))
	}
	if st.BackfillExpired && !before.BackfillExpired {
		log.Printf("[usage-export] hours before %s that the catch-up left unsent are now older than the receiver accepts (400 days) and can no longer be sent",
			bucketOrNone(st.BackfillFrom))
	}
}

// Status is the public status: the stored state plus whether a run is in
// progress, which is kept in memory only. The embedded state's fields are
// flattened into the same JSON object.
type Status struct {
	Running bool `json:"running"`
	storedState
}

// loadState reads the stored status. A value that cannot be parsed is logged
// and treated as "no status yet" so a damaged row never breaks the page or the
// next run, which overwrites it. The alias sync's fields are read on their
// own: damage confined to one of them costs only that field, never the usage
// fields, whose backfill_from is the only record of hours still owed. The
// admin key fingerprints that can still be read are kept, each one alone:
// damage elsewhere, or in another entry, must not let the alias sync send a
// hash it remembered, nor the next write erase it. Only a failed read is
// returned as an error.
func loadState(ctx context.Context, store settingsStore) (storedState, error) {
	data, err := store.LoadUsageExportState(ctx)
	if err != nil {
		return storedState{}, err
	}
	if len(data) == 0 {
		return storedState{}, nil
	}
	// The usage fields: the outer fields hide the embedded alias sync ones,
	// so damage there does not fail this decode.
	var usage struct {
		storedState
		AliasSync            json.RawMessage `json:"alias_sync"`
		AdminKeyFingerprints json.RawMessage `json:"admin_key_fingerprints"`
	}
	state := storedState{}
	if err := json.Unmarshal(data, &usage); err != nil {
		log.Printf("[usage-export] ignoring an unreadable stored status, except the alias sync fields that still read: %v", err)
	} else {
		state = usage.storedState
	}
	// The alias sync's fields, in a pass of their own: a usage field that
	// fails to decode can stop the first pass before them.
	var aliasFields struct {
		AliasSync            json.RawMessage `json:"alias_sync"`
		AdminKeyFingerprints json.RawMessage `json:"admin_key_fingerprints"`
	}
	if json.Unmarshal(data, &aliasFields) != nil {
		return state, nil
	}
	if len(aliasFields.AliasSync) > 0 && json.Unmarshal(aliasFields.AliasSync, &state.AliasSync) != nil {
		log.Printf("[usage-export] ignoring the unreadable alias sync result of the stored status")
		state.AliasSync = nil
	}
	state.AdminKeyFingerprints = decodeFingerprints(aliasFields.AdminKeyFingerprints)
	return state, nil
}

// decodeFingerprints reads the stored admin key fingerprints, keeping every
// entry that is a non-empty string. The entries' text is never logged.
func decodeFingerprints(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		log.Printf("[usage-export] ignoring the unreadable admin key fingerprints of the stored status")
		return nil
	}
	var fingerprints []string
	for _, entry := range entries {
		var fingerprint string
		if json.Unmarshal(entry, &fingerprint) != nil || fingerprint == "" {
			log.Printf("[usage-export] ignoring an unreadable admin key fingerprint of the stored status")
			continue
		}
		fingerprints = append(fingerprints, fingerprint)
	}
	return fingerprints
}
