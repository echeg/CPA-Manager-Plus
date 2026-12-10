package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

const testBotToken = "123456789:AAH-test_token_0123456789abcdefSECRET"

func intPtr(v int) *int       { return &v }
func boolPtr(v bool) *bool    { return &v }
func int64Ptr(v int64) *int64 { return &v }

func storedAlertSettings() appmodel.AlertSettings {
	s := defaultSettings()
	s.Enabled = true
	s.BotToken = testBotToken
	s.ChatID = "-1001234567890"
	return s
}

// unreadableAlertSettings are disabled alerts whose stored token could not be
// decrypted with the current data key.
func unreadableAlertSettings() appmodel.AlertSettings {
	s := defaultSettings()
	s.ChatID = "-1001234567890"
	s.BotTokenUnreadable = true
	s.UnreadableBotToken = "enc:v1:nonce:ciphertext"
	return s
}

func TestMergeSettingsDefaults(t *testing.T) {
	got, err := mergeSettings(appmodel.AlertSettings{}, SettingsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, defaultSettings()) {
		t.Fatalf("an empty save must give the defaults:\n got %+v\nwant %+v", got, defaultSettings())
	}
	want := appmodel.AlertKindToggles{Down: true, Capacity: true, Forecast: true, Fallback: true, CPAUnreachable: true}
	if got.Kinds != want || got.Language != LanguageRU || got.CapacityThreshold != 1 ||
		got.ForecastHorizonHours != 12 || got.DownAfterMinutes != 5 || got.FallbackQuietMinutes != 15 || got.Enabled {
		t.Fatalf("defaults: %+v", got)
	}
}

func TestMergeSettingsBounds(t *testing.T) {
	type field func(*SettingsInput, int)
	setCapacity := func(in *SettingsInput, v int) { in.CapacityThreshold = intPtr(v) }
	setHorizon := func(in *SettingsInput, v int) { in.ForecastHorizonHours = intPtr(v) }
	setDown := func(in *SettingsInput, v int) { in.DownAfterMinutes = intPtr(v) }
	setQuiet := func(in *SettingsInput, v int) { in.FallbackQuietMinutes = intPtr(v) }
	get := map[string]func(appmodel.AlertSettings) int{
		"capacity": func(s appmodel.AlertSettings) int { return s.CapacityThreshold },
		"horizon":  func(s appmodel.AlertSettings) int { return s.ForecastHorizonHours },
		"down":     func(s appmodel.AlertSettings) int { return s.DownAfterMinutes },
		"quiet":    func(s appmodel.AlertSettings) int { return s.FallbackQuietMinutes },
	}
	tests := []struct {
		name      string
		set       field
		low, high int
		code      string
		err       error
	}{
		{"capacity", setCapacity, 0, 50, CodeCapacityThresholdInvalid, ErrCapacityThresholdInvalid},
		{"horizon", setHorizon, 1, 72, CodeForecastHorizonInvalid, ErrForecastHorizonInvalid},
		{"down", setDown, 1, 60, CodeDownAfterInvalid, ErrDownAfterInvalid},
		{"quiet", setQuiet, 1, 240, CodeFallbackQuietInvalid, ErrFallbackQuietInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, v := range []int{tc.low, tc.high} {
				var in SettingsInput
				tc.set(&in, v)
				got, err := mergeSettings(appmodel.AlertSettings{}, in)
				if err != nil {
					t.Fatalf("%d must be accepted: %v", v, err)
				}
				if get[tc.name](got) != v {
					t.Fatalf("%d not kept: %+v", v, got)
				}
			}
			for _, v := range []int{tc.low - 1, tc.high + 1} {
				var in SettingsInput
				tc.set(&in, v)
				_, err := mergeSettings(appmodel.AlertSettings{}, in)
				assertSettingsError(t, err, tc.code, tc.err)
			}
		})
	}
}

func TestMergeSettings(t *testing.T) {
	tests := []struct {
		name     string
		stored   appmodel.AlertSettings
		in       SettingsInput
		check    func(t *testing.T, got appmodel.AlertSettings)
		wantCode string
		wantErr  error
	}{
		{
			name:   "empty token keeps the stored one",
			stored: storedAlertSettings(),
			in:     SettingsInput{Enabled: true, ChatID: "-1001234567890"},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != testBotToken || !got.Enabled {
					t.Fatalf("token not kept: %+v", got)
				}
			},
		},
		{
			name:   "whitespace token keeps the stored one",
			stored: storedAlertSettings(),
			in:     SettingsInput{Enabled: true, BotToken: "   ", ChatID: "-1001234567890"},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != testBotToken {
					t.Fatalf("token not kept: %+v", got)
				}
			},
		},
		{
			name:   "submitted token replaces the stored one",
			stored: storedAlertSettings(),
			in:     SettingsInput{Enabled: true, BotToken: " 42:new_token-value ", ChatID: "-1001234567890"},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != "42:new_token-value" {
					t.Fatalf("token not replaced: %+v", got)
				}
			},
		},
		{
			name:   "clear removes the token of disabled alerts",
			stored: storedAlertSettings(),
			in:     SettingsInput{ClearBotToken: true, ChatID: "-1001234567890"},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != "" || got.Enabled {
					t.Fatalf("token not cleared: %+v", got)
				}
			},
		},
		{
			name:     "token and clear together are rejected",
			stored:   storedAlertSettings(),
			in:       SettingsInput{BotToken: "42:abc", ClearBotToken: true},
			wantCode: CodeBotTokenConflict,
			wantErr:  ErrBotTokenConflict,
		},
		{
			name:     "clear while enabling is rejected",
			stored:   storedAlertSettings(),
			in:       SettingsInput{Enabled: true, ClearBotToken: true, ChatID: "-1001234567890"},
			wantCode: CodeBotTokenRequired,
			wantErr:  ErrBotTokenRequired,
		},
		{
			name:     "a malformed token is rejected",
			in:       SettingsInput{BotToken: "not a token/../x"},
			wantCode: CodeBotTokenInvalid,
			wantErr:  ErrBotTokenInvalid,
		},
		{
			name:     "an oversized token is rejected",
			in:       SettingsInput{BotToken: "1:" + strings.Repeat("a", maxBotTokenLength)},
			wantCode: CodeBotTokenInvalid,
			wantErr:  ErrBotTokenInvalid,
		},
		{
			name:     "enabling without a token is rejected",
			in:       SettingsInput{Enabled: true, ChatID: "-1001234567890"},
			wantCode: CodeBotTokenRequired,
			wantErr:  ErrBotTokenRequired,
		},
		{
			name:     "enabling without a chat id is rejected",
			in:       SettingsInput{Enabled: true, BotToken: testBotToken},
			wantCode: CodeChatIDRequired,
			wantErr:  ErrChatIDRequired,
		},
		{
			name:     "a malformed chat id is rejected",
			in:       SettingsInput{ChatID: "chat 1"},
			wantCode: CodeChatIDInvalid,
			wantErr:  ErrChatIDInvalid,
		},
		{
			name: "numeric and @channel chat ids are accepted",
			in:   SettingsInput{ChatID: " @alerts_channel "},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.ChatID != "@alerts_channel" {
					t.Fatalf("chat id: %q", got.ChatID)
				}
			},
		},
		{
			name:     "an unknown language is rejected",
			in:       SettingsInput{Language: "de"},
			wantCode: CodeLanguageInvalid,
			wantErr:  ErrLanguageInvalid,
		},
		{
			name: "language is case-insensitive",
			in:   SettingsInput{Language: " EN "},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.Language != LanguageEN {
					t.Fatalf("language: %q", got.Language)
				}
			},
		},
		{
			name: "kind toggles: nil means on, false switches off",
			in:   SettingsInput{Kinds: &KindTogglesInput{Forecast: boolPtr(false), Fallback: boolPtr(true)}},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				want := appmodel.AlertKindToggles{Down: true, Capacity: true, Forecast: false, Fallback: true, CPAUnreachable: true}
				if got.Kinds != want {
					t.Fatalf("kinds: %+v", got.Kinds)
				}
			},
		},
		{
			name:   "an empty token keeps an unreadable stored token for a later data key restore",
			stored: unreadableAlertSettings(),
			in:     SettingsInput{ChatID: "-1001234567890", ForecastHorizonHours: intPtr(24)},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != "" || !got.BotTokenUnreadable || got.UnreadableBotToken != "enc:v1:nonce:ciphertext" ||
					got.ForecastHorizonHours != 24 {
					t.Fatalf("unreadable token not kept: %+v", got)
				}
			},
		},
		{
			name:     "enabling with only an unreadable stored token is rejected",
			stored:   unreadableAlertSettings(),
			in:       SettingsInput{Enabled: true, ChatID: "-1001234567890"},
			wantCode: CodeBotTokenUnreadable,
			wantErr:  ErrBotTokenUnreadable,
		},
		{
			name:   "a submitted token replaces an unreadable stored token",
			stored: unreadableAlertSettings(),
			in:     SettingsInput{Enabled: true, BotToken: testBotToken, ChatID: "-1001234567890"},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != testBotToken || got.BotTokenUnreadable || got.UnreadableBotToken != "" {
					t.Fatalf("unreadable token not replaced: %+v", got)
				}
			},
		},
		{
			name:   "clear removes an unreadable stored token",
			stored: unreadableAlertSettings(),
			in:     SettingsInput{ClearBotToken: true},
			check: func(t *testing.T, got appmodel.AlertSettings) {
				if got.BotToken != "" || got.BotTokenUnreadable || got.UnreadableBotToken != "" {
					t.Fatalf("unreadable token not cleared: %+v", got)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mergeSettings(tc.stored, tc.in)
			if tc.wantCode != "" {
				assertSettingsError(t, err, tc.wantCode, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			tc.check(t, got)
		})
	}
}

func TestMergeSettingsErrorsNeverEchoTheToken(t *testing.T) {
	captureLogs(t)
	secret := "99:" + strings.Repeat("S", 300)
	_, err := mergeSettings(appmodel.AlertSettings{}, SettingsInput{BotToken: secret})
	assertSettingsError(t, err, CodeBotTokenInvalid, ErrBotTokenInvalid)
	_, err2 := mergeSettings(appmodel.AlertSettings{}, SettingsInput{BotToken: "bad " + testBotToken})
	assertSettingsError(t, err2, CodeBotTokenInvalid, ErrBotTokenInvalid)
	assertNoSecrets(t, []string{err.Error(), err2.Error()}, secret, testBotToken)
}

func TestNormalizeStored(t *testing.T) {
	got := normalizeStored(appmodel.AlertSettings{
		Language: "de", CapacityThreshold: 0, ForecastHorizonHours: 999, DownAfterMinutes: 0, FallbackQuietMinutes: -1,
	})
	if got.Language != LanguageRU || got.CapacityThreshold != 0 || got.ForecastHorizonHours != 12 ||
		got.DownAfterMinutes != 5 || got.FallbackQuietMinutes != 15 {
		t.Fatalf("normalize: %+v", got)
	}
}

func TestViewSettingsNeverCarriesTheToken(t *testing.T) {
	s := storedAlertSettings()
	s.Revision = 3
	view := viewSettings(s)
	if !view.BotTokenSet || view.BotTokenUnreadable || view.Revision != 3 || view.ChatID != "-1001234567890" {
		t.Fatalf("view: %+v", view)
	}
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecrets(t, []string{string(data)}, testBotToken)

	unreadable := viewSettings(unreadableAlertSettings())
	data, err = json.Marshal(unreadable)
	if err != nil {
		t.Fatal(err)
	}
	if unreadable.BotTokenSet || !unreadable.BotTokenUnreadable {
		t.Fatalf("unreadable view: %+v", unreadable)
	}
	assertNoSecrets(t, []string{string(data)}, "enc:v1:nonce:ciphertext")
}

func TestSaveSettingsRevision(t *testing.T) {
	ctx := context.Background()
	store := testutil.NewStore(t, testutil.NewConfig(t)).Settings

	loaded, err := loadSettings(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, defaultSettings()) {
		t.Fatalf("no stored row must load the defaults: %+v", loaded)
	}

	saved, err := saveSettings(ctx, store, SettingsInput{BotToken: testBotToken, ChatID: "-1001", Revision: int64Ptr(0)})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 1 {
		t.Fatalf("first save revision: %d", saved.Revision)
	}

	// A form loaded before the first save is stale now.
	if _, err := saveSettings(ctx, store, SettingsInput{Enabled: true, Revision: int64Ptr(0)}); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("stale save: want ErrSettingsChanged, got %v", err)
	}

	saved, err = saveSettings(ctx, store, SettingsInput{Enabled: true, ChatID: "-1001", Language: "en", Revision: int64Ptr(1)})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err = loadSettings(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Revision != 2 || !loaded.Enabled || loaded.BotToken != testBotToken || loaded.Language != LanguageEN ||
		saved.Revision != 2 {
		t.Fatalf("after second save: %+v", loaded)
	}

	// A save without a revision is not checked.
	if _, err := saveSettings(ctx, store, SettingsInput{ChatID: "-1001"}); err != nil {
		t.Fatal(err)
	}
	loaded, _ = loadSettings(ctx, store)
	if loaded.Revision != 3 || loaded.Enabled {
		t.Fatalf("after unchecked save: %+v", loaded)
	}

	// A rejected save leaves the stored settings alone.
	if _, err := saveSettings(ctx, store, SettingsInput{CapacityThreshold: intPtr(51), Revision: int64Ptr(3)}); err == nil {
		t.Fatal("want a bounds error")
	}
	if again, _ := loadSettings(ctx, store); again.Revision != 3 {
		t.Fatalf("a rejected save changed the revision: %+v", again)
	}
}

// failingSettingsStore fails the operations whose error is set.
type failingSettingsStore struct{ loadErr, saveErr error }

func (s failingSettingsStore) LoadAlertSettings(context.Context) (appmodel.AlertSettings, bool, error) {
	return appmodel.AlertSettings{}, false, s.loadErr
}
func (s failingSettingsStore) SaveAlertSettings(context.Context, appmodel.AlertSettings) error {
	return s.saveErr
}

func TestSaveSettingsStoreErrors(t *testing.T) {
	boom := errors.New("boom")
	if _, err := loadSettings(context.Background(), failingSettingsStore{loadErr: boom}); !errors.Is(err, boom) {
		t.Fatalf("load error: %v", err)
	}
	if _, err := saveSettings(context.Background(), failingSettingsStore{loadErr: boom}, SettingsInput{}); !errors.Is(err, boom) {
		t.Fatalf("save with a failing load: %v", err)
	}
	// The load succeeds and the write fails.
	_, err := saveSettings(context.Background(), failingSettingsStore{saveErr: boom}, SettingsInput{})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "saving the alert settings") {
		t.Fatalf("save error: %v", err)
	}
}

func assertSettingsError(t *testing.T, err error, code string, want error) {
	t.Helper()
	var se *SettingsError
	if !errors.As(err, &se) {
		t.Fatalf("want *SettingsError %s, got %v", code, err)
	}
	if se.Code != code {
		t.Fatalf("code: want %s, got %s", code, se.Code)
	}
	if !errors.Is(err, want) {
		t.Fatalf("error: want %v, got %v", want, err)
	}
}
