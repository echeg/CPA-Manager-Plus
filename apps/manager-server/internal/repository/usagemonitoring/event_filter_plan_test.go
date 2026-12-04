package usagemonitoring

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func TestAPIKeyFilterSeeksByKeyAndTimeOnProjectionAndRawTail(t *testing.T) {
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := sqliterepo.RunDerivedStartupMaintenance(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	query, args := filteredEventSourceSQL(AnalyticsFilter{
		FromMS: 1, ToMS: 1 + 30*dayMS, APIKeyHashes: []string{"key-a"}, IncludeFailed: true,
	}, 100, "p.total_tokens", "e.total_tokens", eventSourceOptions{})
	rows, err := db.Query("explain query plan "+query, args...)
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

	for _, index := range []string{"idx_usage_events_api_key_timestamp", "idx_usage_monitoring_event_projection_api_key_timestamp"} {
		if !strings.Contains(strings.Join(details, "\n"), index+" (<expr>=? AND timestamp_ms>? AND timestamp_ms<?)") {
			t.Errorf("missing key and time lookup on %s in %v", index, details)
		}
	}
}
