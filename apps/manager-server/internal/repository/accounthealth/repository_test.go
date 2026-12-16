package accounthealth

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := sqliterepo.RunDerivedStartupMaintenance(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestEventsQueryUsesTimestampIndex(t *testing.T) {
	db := openTestDB(t)
	rows, err := db.Query("explain query plan "+eventsQuery(), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(details, "\n"), "idx_usage_events_timestamp (timestamp_ms>? AND timestamp_ms<?)") {
		t.Errorf("plan does not use timestamp index: %v", details)
	}
}

func TestLoadEventsReadsWindow(t *testing.T) {
	db := openTestDB(t)
	ins := `insert into usage_events (event_hash, timestamp_ms, timestamp, model, created_at_ms,
		auth_index, provider, auth_type, requested_model, failed, fail_status_code, fail_body, ttft_ms)
		values (?, ?, 'ts', ?, 1, ?, ?, ?, ?, ?, ?, ?, ?)`
	rows := [][]any{
		{"h0", 100, "m", "a0", "codex", "oauth", "m", 0, 0, "", 10},
		{"h1", 1500, "m", "a1", "codex", "oauth", "req-m", 0, 0, "", 1200},
		{"h2", 2000, "m", "a2", "codex", "oauth", "m", 1, 502, `{"error":"bad"}`, 0},
	}
	for _, r := range rows {
		if _, err := db.Exec(ins, r...); err != nil {
			t.Fatal(err)
		}
	}
	events, err := New(db).LoadEvents(context.Background(), 1000, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events: %+v", len(events), events)
	}
	byAuth := map[string]int{}
	for i, e := range events {
		byAuth[e.AuthIndex] = i
	}
	ok, bad := events[byAuth["a1"]], events[byAuth["a2"]]
	if ok.Failed || ok.RequestedModel != "req-m" || ok.AuthType != "oauth" || ok.Provider != "codex" || ok.TTFTMS != 1200 {
		t.Errorf("ok event mapped wrong: %+v", ok)
	}
	if !bad.Failed || bad.StatusCode != 502 || bad.FailBody != `{"error":"bad"}` || bad.TTFTMS != 0 {
		t.Errorf("failed event mapped wrong: %+v", bad)
	}
}
