package setting

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

const alertTestBotToken = "123456789:AAH-alert_token_0123456789SECRET"

func sampleAlertSettings() model.AlertSettings {
	return model.AlertSettings{
		Enabled:              true,
		BotToken:             alertTestBotToken,
		ChatID:               "-1001234567890",
		Language:             "en",
		CapacityThreshold:    2,
		ForecastHorizonHours: 24,
		DownAfterMinutes:     7,
		FallbackQuietMinutes: 30,
		Kinds:                model.AlertKindToggles{Down: true, Capacity: true, Forecast: false, Fallback: true, CPAUnreachable: true},
		Revision:             4,
	}
}

func assertAlertSettingsFields(t *testing.T, got model.AlertSettings) {
	t.Helper()
	want := sampleAlertSettings()
	if got.ChatID != want.ChatID || got.Language != want.Language || got.Enabled != want.Enabled ||
		got.CapacityThreshold != want.CapacityThreshold || got.ForecastHorizonHours != want.ForecastHorizonHours ||
		got.DownAfterMinutes != want.DownAfterMinutes || got.FallbackQuietMinutes != want.FallbackQuietMinutes ||
		got.Kinds != want.Kinds || got.Revision != want.Revision {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestAlertSettingsEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	repo := New(db, newTestProtector(t, 1))

	if _, ok, err := repo.LoadAlertSettings(ctx); ok || err != nil {
		t.Fatalf("empty load: ok=%v err=%v", ok, err)
	}
	if err := repo.SaveAlertSettings(ctx, sampleAlertSettings()); err != nil {
		t.Fatal(err)
	}

	raw := storedValue(t, db, alertSettingsKey)
	if strings.Contains(raw, alertTestBotToken) {
		t.Fatalf("stored value carries the plaintext token: %s", raw)
	}
	if !strings.Contains(raw, `"bot_token":"enc:v1:`) {
		t.Fatalf("stored token is not in the enc:v1: form: %s", raw)
	}

	got, ok, err := repo.LoadAlertSettings(ctx)
	if err != nil || !ok {
		t.Fatalf("load: ok=%v err=%v", ok, err)
	}
	if got.BotToken != alertTestBotToken || got.BotTokenUnreadable {
		t.Fatalf("token round trip: %+v", got)
	}
	assertAlertSettingsFields(t, got)
	if got.UpdatedAtMS == 0 {
		t.Fatal("updated_at_ms not set")
	}
}

func TestAlertSettingsWithoutProtectorRoundTripsPlaintext(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	repo := New(db)

	if err := repo.SaveAlertSettings(ctx, sampleAlertSettings()); err != nil {
		t.Fatal(err)
	}
	if raw := storedValue(t, db, alertSettingsKey); !strings.Contains(raw, alertTestBotToken) {
		t.Fatalf("expected plaintext passthrough without a protector: %s", raw)
	}
	got, ok, err := repo.LoadAlertSettings(ctx)
	if err != nil || !ok || got.BotToken != alertTestBotToken || got.BotTokenUnreadable {
		t.Fatalf("load: %+v ok=%v err=%v", got, ok, err)
	}
	assertAlertSettingsFields(t, got)
}

func TestAlertSettingsUnreadableToken(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	if err := New(db, newTestProtector(t, 1)).SaveAlertSettings(ctx, sampleAlertSettings()); err != nil {
		t.Fatal(err)
	}

	logs := captureLog(t)
	other := New(db, newTestProtector(t, 2))
	got, ok, err := other.LoadAlertSettings(ctx)
	if err != nil || !ok {
		t.Fatalf("load with another protector must not fail: ok=%v err=%v", ok, err)
	}
	if got.BotToken != "" || !got.BotTokenUnreadable || !strings.HasPrefix(got.UnreadableBotToken, "enc:v1:") {
		t.Fatalf("want empty token and the unreadable marker, got %+v", got)
	}
	assertAlertSettingsFields(t, got)
	out := logs.String()
	if strings.Count(out, "[alerts]") != 1 {
		t.Fatalf("want one [alerts] log line, got %q", out)
	}
	if strings.Contains(out, "enc:v1:") || strings.Contains(out, alertTestBotToken) {
		t.Fatalf("log line carries the stored value: %q", out)
	}

	for range 3 {
		if _, _, err := other.LoadAlertSettings(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(logs.String(), "[alerts]"); got != 1 {
		t.Fatalf("repeated loads must not log again, got %d lines: %q", got, logs.String())
	}

	// The usage export key has its own once-only log state: an unreadable
	// usage export key is still logged after the bot token was.
	if err := New(db, newTestProtector(t, 1)).SaveUsageExportSettings(ctx, sampleUsageExportSettings()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := other.LoadUsageExportSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(logs.String(), "[usage-export]"); got != 1 {
		t.Fatalf("the usage export key must log on its own, got %q", logs.String())
	}

	// Another unreadable token (saved under yet another data.key) is logged
	// once more.
	if err := New(db, newTestProtector(t, 3)).SaveAlertSettings(ctx, sampleAlertSettings()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := other.LoadAlertSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(logs.String(), "[alerts]"); got != 2 {
		t.Fatalf("a different unreadable value must be logged, got %d lines: %q", got, logs.String())
	}

	replaced := sampleAlertSettings()
	replaced.BotToken = "42:new_token"
	if err := other.SaveAlertSettings(ctx, replaced); err != nil {
		t.Fatal(err)
	}
	got, _, err = other.LoadAlertSettings(ctx)
	if err != nil || got.BotToken != "42:new_token" || got.BotTokenUnreadable {
		t.Fatalf("after saving a new token: %+v err=%v", got, err)
	}
}

// TestAlertSettingsSaveKeepsAnUnreadableToken covers saving other settings
// while the stored token cannot be decrypted: the ciphertext is written back
// unchanged, so restoring the original data key recovers it.
func TestAlertSettingsSaveKeepsAnUnreadableToken(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	original := New(db, newTestProtector(t, 1))
	if err := original.SaveAlertSettings(ctx, sampleAlertSettings()); err != nil {
		t.Fatal(err)
	}
	ciphertext := storedAlertBotToken(t, db)

	_ = captureLog(t)
	other := New(db, newTestProtector(t, 2))
	loaded, _, err := other.LoadAlertSettings(ctx)
	if err != nil || !loaded.BotTokenUnreadable || loaded.UnreadableBotToken != ciphertext {
		t.Fatalf("load with another protector: %+v err=%v", loaded, err)
	}
	loaded.ForecastHorizonHours = 48
	if err := other.SaveAlertSettings(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	if got := storedAlertBotToken(t, db); got != ciphertext {
		t.Fatalf("the stored token changed from %q to %q", ciphertext, got)
	}

	got, _, err := original.LoadAlertSettings(ctx)
	if err != nil || got.BotToken != alertTestBotToken || got.BotTokenUnreadable || got.ForecastHorizonHours != 48 {
		t.Fatalf("after restoring the data key: %+v err=%v", got, err)
	}
}

func storedAlertBotToken(t *testing.T, db *sql.DB) string {
	t.Helper()
	var stored struct {
		BotToken string `json:"bot_token"`
	}
	if err := json.Unmarshal([]byte(storedValue(t, db, alertSettingsKey)), &stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.BotToken, "enc:v1:") {
		t.Fatalf("the stored token is not protected: %q", stored.BotToken)
	}
	return stored.BotToken
}

func TestAlertStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	repo := New(openSettingsDB(t), newTestProtector(t, 1))

	data, err := repo.LoadAlertState(ctx)
	if err != nil || data != nil {
		t.Fatalf("empty state: %q err=%v", data, err)
	}
	for _, value := range []string{`{"firing":[{"key":"capacity:claude"}]}`, `{"firing":[]}`} {
		if err := repo.SaveAlertState(ctx, []byte(value)); err != nil {
			t.Fatal(err)
		}
		data, err = repo.LoadAlertState(ctx)
		if err != nil || string(data) != value {
			t.Fatalf("state: %q err=%v", data, err)
		}
	}
	// The usage export state lives under its own key.
	if other, err := repo.LoadUsageExportState(ctx); err != nil || other != nil {
		t.Fatalf("usage export state must stay empty: %q err=%v", other, err)
	}
}
