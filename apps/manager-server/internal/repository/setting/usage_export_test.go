package setting

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"

	_ "modernc.org/sqlite"
)

const usageExportTestKey = "lmx_svc_0123456789abcdefSECRET"

func openSettingsDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("create table settings(key text primary key,value text not null,updated_at_ms integer not null)"); err != nil {
		t.Fatal(err)
	}
	return db
}

func newTestProtector(t *testing.T, seed byte) *security.Protector {
	t.Helper()
	p, err := security.NewProtector(bytes.Repeat([]byte{seed}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func storedValue(t *testing.T, db *sql.DB, key string) string {
	t.Helper()
	var raw string
	if err := db.QueryRow("select value from settings where key = ?", key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

func sampleUsageExportSettings() model.UsageExportSettings {
	return model.UsageExportSettings{
		Enabled:         true,
		ReceiverBaseURL: "https://billing.example.com",
		ServiceKey:      usageExportTestKey,
		Source:          "cpa-main",
		IntervalMinutes: 7,
	}
}

func TestUsageExportSettingsEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	repo := New(db, newTestProtector(t, 1))

	if _, ok, err := repo.LoadUsageExportSettings(ctx); ok || err != nil {
		t.Fatalf("empty load: ok=%v err=%v", ok, err)
	}
	if err := repo.SaveUsageExportSettings(ctx, sampleUsageExportSettings()); err != nil {
		t.Fatal(err)
	}

	raw := storedValue(t, db, usageExportSettingsKey)
	if strings.Contains(raw, usageExportTestKey) {
		t.Fatalf("stored value carries the plaintext key: %s", raw)
	}
	if !strings.Contains(raw, `"service_key":"enc:v1:`) {
		t.Fatalf("stored key is not in the enc:v1: form: %s", raw)
	}

	got, ok, err := repo.LoadUsageExportSettings(ctx)
	if err != nil || !ok {
		t.Fatalf("load: ok=%v err=%v", ok, err)
	}
	want := sampleUsageExportSettings()
	if got.ServiceKey != want.ServiceKey || got.ReceiverBaseURL != want.ReceiverBaseURL ||
		got.Source != want.Source || got.IntervalMinutes != want.IntervalMinutes || !got.Enabled {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if got.ServiceKeyUnreadable {
		t.Fatal("a readable key is marked unreadable")
	}
	if got.UpdatedAtMS == 0 {
		t.Fatal("updated_at_ms not set")
	}
}

func TestUsageExportSettingsWithoutProtectorRoundTripsPlaintext(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	repo := New(db)

	if err := repo.SaveUsageExportSettings(ctx, sampleUsageExportSettings()); err != nil {
		t.Fatal(err)
	}
	if raw := storedValue(t, db, usageExportSettingsKey); !strings.Contains(raw, usageExportTestKey) {
		t.Fatalf("expected plaintext passthrough without a protector: %s", raw)
	}
	got, ok, err := repo.LoadUsageExportSettings(ctx)
	if err != nil || !ok || got.ServiceKey != usageExportTestKey || got.ServiceKeyUnreadable {
		t.Fatalf("load: %+v ok=%v err=%v", got, ok, err)
	}
}

func TestUsageExportSettingsUnreadableKey(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	if err := New(db, newTestProtector(t, 1)).SaveUsageExportSettings(ctx, sampleUsageExportSettings()); err != nil {
		t.Fatal(err)
	}

	logs := captureLog(t)
	other := New(db, newTestProtector(t, 2))
	got, ok, err := other.LoadUsageExportSettings(ctx)
	if err != nil || !ok {
		t.Fatalf("load with another protector must not fail: ok=%v err=%v", ok, err)
	}
	if got.ServiceKey != "" || !got.ServiceKeyUnreadable {
		t.Fatalf("want empty key and the unreadable marker, got %+v", got)
	}
	if got.ReceiverBaseURL != "https://billing.example.com" || got.Source != "cpa-main" {
		t.Fatalf("the other settings must survive: %+v", got)
	}
	out := logs.String()
	if strings.Count(out, "[usage-export]") != 1 {
		t.Fatalf("want one [usage-export] log line, got %q", out)
	}
	if strings.Contains(out, "enc:v1:") || strings.Contains(out, usageExportTestKey) {
		t.Fatalf("log line carries the stored value: %q", out)
	}

	// The scheduler and the panel keep reading the settings; the same
	// unreadable value is not logged again.
	for range 3 {
		if _, _, err := other.LoadUsageExportSettings(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(logs.String(), "[usage-export]"); got != 1 {
		t.Fatalf("repeated loads must not log again, got %d lines: %q", got, logs.String())
	}

	// Another unreadable value (a key saved under yet another data.key) is
	// logged once more.
	if err := New(db, newTestProtector(t, 3)).SaveUsageExportSettings(ctx, sampleUsageExportSettings()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := other.LoadUsageExportSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(logs.String(), "[usage-export]"); got != 2 {
		t.Fatalf("a different unreadable value must be logged, got %d lines: %q", got, logs.String())
	}

	replaced := sampleUsageExportSettings()
	replaced.ServiceKey = "lmx_svc_new_key"
	if err := other.SaveUsageExportSettings(ctx, replaced); err != nil {
		t.Fatal(err)
	}
	got, _, err = other.LoadUsageExportSettings(ctx)
	if err != nil || got.ServiceKey != "lmx_svc_new_key" || got.ServiceKeyUnreadable {
		t.Fatalf("after saving a new key: %+v err=%v", got, err)
	}
}

// TestUsageExportSettingsSaveKeepsAnUnreadableKey covers saving other
// settings while the stored key cannot be decrypted: the ciphertext is
// written back unchanged, so restoring the original data key recovers it.
func TestUsageExportSettingsSaveKeepsAnUnreadableKey(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	original := New(db, newTestProtector(t, 1))
	if err := original.SaveUsageExportSettings(ctx, sampleUsageExportSettings()); err != nil {
		t.Fatal(err)
	}
	ciphertext := storedUsageExportKey(t, db)

	_ = captureLog(t)
	other := New(db, newTestProtector(t, 2))
	loaded, _, err := other.LoadUsageExportSettings(ctx)
	if err != nil || !loaded.ServiceKeyUnreadable || loaded.UnreadableServiceKey != ciphertext {
		t.Fatalf("load with another protector: %+v err=%v", loaded, err)
	}
	loaded.IntervalMinutes = 15
	if err := other.SaveUsageExportSettings(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	if got := storedUsageExportKey(t, db); got != ciphertext {
		t.Fatalf("the stored key changed from %q to %q", ciphertext, got)
	}

	got, _, err := original.LoadUsageExportSettings(ctx)
	if err != nil || got.ServiceKey != usageExportTestKey || got.ServiceKeyUnreadable || got.IntervalMinutes != 15 {
		t.Fatalf("after restoring the data key: %+v err=%v", got, err)
	}
}

func storedUsageExportKey(t *testing.T, db *sql.DB) string {
	t.Helper()
	var stored struct {
		ServiceKey string `json:"service_key"`
	}
	if err := json.Unmarshal([]byte(storedValue(t, db, usageExportSettingsKey)), &stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.ServiceKey, "enc:v1:") {
		t.Fatalf("the stored key is not protected: %q", stored.ServiceKey)
	}
	return stored.ServiceKey
}

func TestUsageExportStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	repo := New(openSettingsDB(t), newTestProtector(t, 1))

	data, err := repo.LoadUsageExportState(ctx)
	if err != nil || data != nil {
		t.Fatalf("empty state: %q err=%v", data, err)
	}
	for _, value := range []string{`{"last_error":"first"}`, `{"last_error":""}`} {
		if err := repo.SaveUsageExportState(ctx, []byte(value)); err != nil {
			t.Fatal(err)
		}
		data, err = repo.LoadUsageExportState(ctx)
		if err != nil || string(data) != value {
			t.Fatalf("state: %q err=%v", data, err)
		}
	}
}
