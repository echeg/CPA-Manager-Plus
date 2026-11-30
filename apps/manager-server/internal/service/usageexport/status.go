package usageexport

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

// Run triggers recorded in the status.
const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
)

// RunSummary describes the last finished run. The first_*_bucket values name
// the hour to pass as `from` in a manual run.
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
}

// storedState is the persisted part of the status, written once per run.
type storedState struct {
	LastFinishedAt *time.Time  `json:"last_finished_at"`
	LastSuccessAt  *time.Time  `json:"last_success_at"`
	LastError      string      `json:"last_error"`
	LastRun        *RunSummary `json:"last_run"`
}

// Status is the public status: the stored state plus whether a run is in
// progress, which is kept in memory only.
type Status struct {
	Running        bool        `json:"running"`
	LastFinishedAt *time.Time  `json:"last_finished_at"`
	LastSuccessAt  *time.Time  `json:"last_success_at"`
	LastError      string      `json:"last_error"`
	LastRun        *RunSummary `json:"last_run"`
}

func (s storedState) status(running bool) Status {
	return Status{
		Running:        running,
		LastFinishedAt: s.LastFinishedAt,
		LastSuccessAt:  s.LastSuccessAt,
		LastError:      s.LastError,
		LastRun:        s.LastRun,
	}
}

// loadState reads the stored status. A value that cannot be parsed is logged
// and treated as "no status yet" so a damaged row never breaks the page or the
// next run, which overwrites it. Only a failed read is returned as an error.
func loadState(ctx context.Context, store settingsStore) (storedState, error) {
	data, err := store.LoadUsageExportState(ctx)
	if err != nil {
		return storedState{}, err
	}
	if len(data) == 0 {
		return storedState{}, nil
	}
	var state storedState
	if err := json.Unmarshal(data, &state); err != nil {
		log.Printf("[usage-export] ignoring an unreadable stored status: %v", err)
		return storedState{}, nil
	}
	return state, nil
}
