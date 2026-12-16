// Package accounthealth reads recent usage events for account health scoring.
package accounthealth

import (
	"context"
	"database/sql"

	healthrules "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/accounthealth"
)

// Repository loads usage events for account health evaluation.
type Repository interface {
	LoadEvents(ctx context.Context, sinceMS, untilMS int64) ([]healthrules.Event, error)
}

type repository struct {
	db *sql.DB
}

// New creates the account health repository.
func New(db *sql.DB) Repository {
	return &repository{db: db}
}

// eventsQuery is a plain timestamp range read. It deliberately does not pin an
// index (INDEXED BY fails hard when startup maintenance has not built it yet);
// a test asserts the planner still picks a timestamp range SEARCH.
func eventsQuery() string {
	return `select coalesce(auth_index,''), coalesce(provider,''), coalesce(auth_type,''),
		coalesce(model,''), coalesce(requested_model,''), failed,
		coalesce(fail_status_code,0), coalesce(header_error_code,''),
		case when failed=1 then substr(coalesce(fail_body,''),1,4096) else '' end,
		coalesce(ttft_ms,0)
	from usage_events
	where timestamp_ms > ? and timestamp_ms <= ?`
}

func (r *repository) LoadEvents(ctx context.Context, sinceMS, untilMS int64) ([]healthrules.Event, error) {
	rows, err := r.db.QueryContext(ctx, eventsQuery(), sinceMS, untilMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []healthrules.Event
	for rows.Next() {
		var e healthrules.Event
		var failed int
		if err := rows.Scan(&e.AuthIndex, &e.Provider, &e.AuthType, &e.Model, &e.RequestedModel,
			&failed, &e.StatusCode, &e.HeaderErrorCode, &e.FailBody, &e.TTFTMS); err != nil {
			return nil, err
		}
		e.Failed = failed != 0
		events = append(events, e)
	}
	return events, rows.Err()
}
