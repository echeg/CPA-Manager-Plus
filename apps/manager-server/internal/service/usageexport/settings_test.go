package usageexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

const storedKey = "svc_stored_key_0123456789"

func intPtr(v int) *int { return &v }

func storedSettings() appmodel.UsageExportSettings {
	return appmodel.UsageExportSettings{
		Enabled:         true,
		ReceiverBaseURL: "https://billing.example.com/base",
		ServiceKey:      storedKey,
		Source:          "cpa-main",
		IntervalMinutes: 10,
	}
}

// unreadableSettings is a disabled export whose stored key could not be
// decrypted with the current data key.
func unreadableSettings() appmodel.UsageExportSettings {
	return appmodel.UsageExportSettings{
		ReceiverBaseURL:      "https://billing.example.com/base",
		Source:               "cpa-main",
		IntervalMinutes:      10,
		ServiceKeyUnreadable: true,
		UnreadableServiceKey: "enc:v1:nonce:ciphertext",
	}
}

func TestMergeSettings(t *testing.T) {
	tests := []struct {
		name     string
		stored   appmodel.UsageExportSettings
		in       SettingsInput
		want     appmodel.UsageExportSettings
		wantCode string
		wantErr  error
	}{
		{
			name:   "empty key keeps the stored one",
			stored: storedSettings(),
			in:     SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", Source: "cpa-main", IntervalMinutes: intPtr(10)},
			want:   storedSettings(),
		},
		{
			name:   "whitespace key keeps the stored one",
			stored: storedSettings(),
			in:     SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: "   ", Source: "cpa-main", IntervalMinutes: intPtr(10)},
			want:   storedSettings(),
		},
		{
			name:   "an empty key keeps an unreadable stored key for a later data key restore",
			stored: unreadableSettings(),
			in:     SettingsInput{ReceiverBaseURL: "https://billing.example.com/base", Source: "cpa-main", IntervalMinutes: intPtr(15)},
			want: appmodel.UsageExportSettings{
				ReceiverBaseURL: "https://billing.example.com/base", Source: "cpa-main", IntervalMinutes: 15,
				ServiceKeyUnreadable: true, UnreadableServiceKey: "enc:v1:nonce:ciphertext",
			},
		},
		{
			name:     "an unreadable stored key counts as a key when the origin changes",
			stored:   unreadableSettings(),
			in:       SettingsInput{ReceiverBaseURL: "https://other.example.com/base", Source: "cpa-main"},
			wantCode: CodeServiceKeyRequiredForNewReceiver,
			wantErr:  ErrServiceKeyRequiredForNewReceiver,
		},
		{
			name:   "clear removes an unreadable stored key",
			stored: unreadableSettings(),
			in:     SettingsInput{ReceiverBaseURL: "https://other.example.com/base", ClearServiceKey: true, Source: "cpa-main"},
			want: appmodel.UsageExportSettings{
				ReceiverBaseURL: "https://other.example.com/base", Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes,
			},
		},
		{
			name:   "a submitted key replaces an unreadable stored key",
			stored: unreadableSettings(),
			in:     SettingsInput{ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: "new-key", Source: "cpa-main"},
			want: appmodel.UsageExportSettings{
				ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: "new-key", Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes,
			},
		},
		{
			name:     "enabling with only an unreadable stored key is rejected",
			stored:   unreadableSettings(),
			in:       SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", Source: "cpa-main"},
			wantCode: CodeServiceKeyRequired,
			wantErr:  ErrServiceKeyRequired,
		},
		{
			name:   "submitted key replaces the stored one",
			stored: storedSettings(),
			in:     SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: " new-key ", Source: "cpa-main", IntervalMinutes: intPtr(10)},
			want: appmodel.UsageExportSettings{
				Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: "new-key", Source: "cpa-main", IntervalMinutes: 10,
			},
		},
		{
			name:   "clear removes the key of a disabled export",
			stored: storedSettings(),
			in:     SettingsInput{ReceiverBaseURL: "https://billing.example.com/base", ClearServiceKey: true, Source: "cpa-main"},
			want: appmodel.UsageExportSettings{
				ReceiverBaseURL: "https://billing.example.com/base", Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes,
			},
		},
		{
			name:     "clear while enabling is rejected",
			stored:   storedSettings(),
			in:       SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", ClearServiceKey: true, Source: "cpa-main"},
			wantCode: CodeServiceKeyRequired,
			wantErr:  ErrServiceKeyRequired,
		},
		{
			name:     "key and clear together are rejected",
			stored:   storedSettings(),
			in:       SettingsInput{ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: "k", ClearServiceKey: true},
			wantCode: CodeServiceKeyConflict,
			wantErr:  ErrServiceKeyConflict,
		},
		{
			name:     "enable without any key is rejected",
			in:       SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com", Source: "cpa-main"},
			wantCode: CodeServiceKeyRequired,
			wantErr:  ErrServiceKeyRequired,
		},
		{
			name:     "enable without a URL is rejected",
			in:       SettingsInput{Enabled: true, ServiceKey: "k", Source: "cpa-main"},
			wantCode: CodeReceiverURLInvalid,
			wantErr:  ErrReceiverURLRequired,
		},
		{
			name:     "enable without a source is rejected",
			in:       SettingsInput{Enabled: true, ReceiverBaseURL: "https://billing.example.com", ServiceKey: "k"},
			wantCode: CodeSourceInvalid,
			wantErr:  ErrSourceRequired,
		},
		{
			name: "a disabled export may be saved partially filled",
			in:   SettingsInput{Source: "cpa-main"},
			want: appmodel.UsageExportSettings{Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes},
		},
		{
			name:   "same origin with a changed path keeps the key",
			stored: storedSettings(),
			in:     SettingsInput{Enabled: true, ReceiverBaseURL: "HTTPS://Billing.Example.com:443/other/", Source: "cpa-main", IntervalMinutes: intPtr(10)},
			want: appmodel.UsageExportSettings{
				Enabled: true, ReceiverBaseURL: "https://billing.example.com/other", ServiceKey: storedKey, Source: "cpa-main", IntervalMinutes: 10,
			},
		},
		{
			name:     "changed host without a key is rejected",
			stored:   storedSettings(),
			in:       SettingsInput{Enabled: true, ReceiverBaseURL: "https://evil.example.com/base", Source: "cpa-main"},
			wantCode: CodeServiceKeyRequiredForNewReceiver,
			wantErr:  ErrServiceKeyRequiredForNewReceiver,
		},
		{
			name:     "changed port without a key is rejected",
			stored:   storedSettings(),
			in:       SettingsInput{ReceiverBaseURL: "https://billing.example.com:8443/base"},
			wantCode: CodeServiceKeyRequiredForNewReceiver,
			wantErr:  ErrServiceKeyRequiredForNewReceiver,
		},
		{
			name: "changed scheme without a key is rejected",
			stored: appmodel.UsageExportSettings{
				ReceiverBaseURL: "http://localhost:8080", ServiceKey: storedKey, Source: "cpa-main",
			},
			in:       SettingsInput{ReceiverBaseURL: "https://localhost:8080"},
			wantCode: CodeServiceKeyRequiredForNewReceiver,
			wantErr:  ErrServiceKeyRequiredForNewReceiver,
		},
		{
			name: "a key stored without a URL is not carried to a new URL",
			stored: appmodel.UsageExportSettings{
				ServiceKey: storedKey, Source: "cpa-main",
			},
			in:       SettingsInput{ReceiverBaseURL: "https://billing.example.com"},
			wantCode: CodeServiceKeyRequiredForNewReceiver,
			wantErr:  ErrServiceKeyRequiredForNewReceiver,
		},
		{
			name:   "changed host with a key is accepted",
			stored: storedSettings(),
			in:     SettingsInput{Enabled: true, ReceiverBaseURL: "https://other.example.com", ServiceKey: "other-key", Source: "cpa-main"},
			want: appmodel.UsageExportSettings{
				Enabled: true, ReceiverBaseURL: "https://other.example.com", ServiceKey: "other-key", Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes,
			},
		},
		{
			name:   "changed host with clear is accepted",
			stored: storedSettings(),
			in:     SettingsInput{ReceiverBaseURL: "https://other.example.com", ClearServiceKey: true},
			want:   appmodel.UsageExportSettings{ReceiverBaseURL: "https://other.example.com", IntervalMinutes: defaultIntervalMinutes},
		},
		{
			name:   "removing the URL keeps the key without sending it anywhere",
			stored: storedSettings(),
			in:     SettingsInput{Source: "cpa-main"},
			want:   appmodel.UsageExportSettings{ServiceKey: storedKey, Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes},
		},
		{
			name:     "bad URL",
			in:       SettingsInput{ReceiverBaseURL: "ftp://billing.example.com"},
			wantCode: CodeReceiverURLInvalid,
			wantErr:  ErrReceiverURLInvalid,
		},
		{
			name:     "plain http outside loopback",
			in:       SettingsInput{ReceiverBaseURL: "http://billing.example.com"},
			wantCode: CodeReceiverURLInvalid,
			wantErr:  ErrReceiverURLInsecure,
		},
		{
			name:     "bad source",
			in:       SettingsInput{Source: "CPA_Main"},
			wantCode: CodeSourceInvalid,
			wantErr:  ErrInvalidSource,
		},
		{
			name:     "interval zero",
			in:       SettingsInput{IntervalMinutes: intPtr(0)},
			wantCode: CodeIntervalInvalid,
			wantErr:  ErrIntervalInvalid,
		},
		{
			name:     "interval above 60",
			in:       SettingsInput{IntervalMinutes: intPtr(61)},
			wantCode: CodeIntervalInvalid,
			wantErr:  ErrIntervalInvalid,
		},
		{
			name: "interval lower bound is accepted",
			in:   SettingsInput{IntervalMinutes: intPtr(1)},
			want: appmodel.UsageExportSettings{IntervalMinutes: 1},
		},
		{
			name: "interval upper bound is accepted",
			in:   SettingsInput{IntervalMinutes: intPtr(60)},
			want: appmodel.UsageExportSettings{IntervalMinutes: 60},
		},
		{
			name:   "absent interval is the default",
			stored: storedSettings(),
			in:     SettingsInput{ReceiverBaseURL: "https://billing.example.com/base", Source: "cpa-main"},
			want: appmodel.UsageExportSettings{
				ReceiverBaseURL: "https://billing.example.com/base", ServiceKey: storedKey, Source: "cpa-main", IntervalMinutes: defaultIntervalMinutes,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mergeSettings(tt.stored, tt.in)
			if tt.wantCode != "" {
				var se *SettingsError
				if !errors.As(err, &se) {
					t.Fatalf("want SettingsError %s, got %v", tt.wantCode, err)
				}
				if se.Code != tt.wantCode {
					t.Fatalf("code = %s, want %s", se.Code, tt.wantCode)
				}
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestViewSettingsNeverCarriesTheKey(t *testing.T) {
	tests := []struct {
		name string
		in   appmodel.UsageExportSettings
		want SettingsView
	}{
		{
			name: "defaults",
			want: SettingsView{IntervalMinutes: defaultIntervalMinutes},
		},
		{
			name: "configured",
			in:   storedSettings(),
			want: SettingsView{
				Enabled: true, ReceiverBaseURL: "https://billing.example.com/base", ServiceKeyConfigured: true,
				Source: "cpa-main", IntervalMinutes: 10,
			},
		},
		{
			name: "unreadable",
			in:   appmodel.UsageExportSettings{ReceiverBaseURL: "https://billing.example.com", ServiceKeyUnreadable: true, IntervalMinutes: 99},
			want: SettingsView{
				ReceiverBaseURL: "https://billing.example.com", ServiceKeyUnreadable: true, IntervalMinutes: defaultIntervalMinutes,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := viewSettings(tt.in)
			if got != tt.want {
				t.Fatalf("got  %+v\nwant %+v", got, tt.want)
			}
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), storedKey) || strings.Contains(string(data), `"service_key"`) {
				t.Fatalf("view carries the key: %s", data)
			}
		})
	}
}

// stateStore is a settingsStore with a fixed stored state. Like the SQLite
// repository, its state methods fail on a done context.
type stateStore struct {
	data    []byte
	loadErr error
	saveErr error
	// onSave, when set, sees every state value before it is stored.
	onSave func(data []byte)
	// settings are the stored settings; settingsErr fails reading them.
	settings    appmodel.UsageExportSettings
	settingsErr error
}

func (s *stateStore) LoadUsageExportSettings(context.Context) (appmodel.UsageExportSettings, bool, error) {
	return s.settings, false, s.settingsErr
}
func (s *stateStore) SaveUsageExportSettings(context.Context, appmodel.UsageExportSettings) error {
	return nil
}
func (s *stateStore) LoadUsageExportState(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.data, s.loadErr
}
func (s *stateStore) SaveUsageExportState(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.onSave != nil {
		s.onSave(data)
	}
	if s.saveErr != nil {
		return s.saveErr
	}
	s.data = data
	return nil
}

func captureLogs(t *testing.T) *bytes.Buffer {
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

func TestLoadStateCorruptValueIsNoStatusYet(t *testing.T) {
	ctx := context.Background()
	db := testutil.NewStore(t, testutil.NewConfig(t))
	if err := db.Settings.SaveUsageExportState(ctx, []byte(`{"last_error": "unterminated`)); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	state, err := loadState(ctx, db.Settings)
	if err != nil {
		t.Fatalf("a corrupt status must not be an error: %v", err)
	}
	if !reflect.DeepEqual(state, storedState{}) {
		t.Fatalf("want an empty status, got %+v", state)
	}
	if !strings.Contains(logs.String(), "[usage-export]") {
		t.Fatalf("the corrupt status was not logged: %q", logs.String())
	}
}

func TestLoadStateMissingAndReadError(t *testing.T) {
	ctx := context.Background()
	state, err := loadState(ctx, &stateStore{})
	if err != nil || !reflect.DeepEqual(state, storedState{}) {
		t.Fatalf("missing state: %+v err=%v", state, err)
	}
	boom := errors.New("disk gone")
	if _, err := loadState(ctx, &stateStore{loadErr: boom}); !errors.Is(err, boom) {
		t.Fatalf("a failed read must be returned: %v", err)
	}
}

// TestLoadStateKeepsTheUsageFieldsOfDamagedAliasSyncFields damages only the
// alias sync's fields: the usage fields, backfill_from above all, are kept,
// and so is every fingerprint entry that still reads. The damaged fields are
// logged without their content.
func TestLoadStateKeepsTheUsageFieldsOfDamagedAliasSyncFields(t *testing.T) {
	const fingerprint = "00ff.abcdef"
	usage := `"last_error":"boom","backfill_from":"2026-12-09T03:00:00Z","backfill_until":"2026-12-09T05:00:00Z"`
	for name, tc := range map[string]struct {
		fields string
		want   []string
	}{
		"a fingerprint entry":     {fields: `"admin_key_fingerprints":[true,"` + fingerprint + `"]`, want: []string{fingerprint}},
		"the fingerprints":        {fields: `"admin_key_fingerprints":{"a":"` + fingerprint + `"}`},
		"the alias sync result":   {fields: `"alias_sync":{"outcome":"ok","sent":"many"},"admin_key_fingerprints":["` + fingerprint + `"]`, want: []string{fingerprint}},
		"an alias sync non-value": {fields: `"alias_sync":5,"admin_key_fingerprints":["` + fingerprint + `"]`, want: []string{fingerprint}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			got, err := loadState(context.Background(), &stateStore{data: []byte(`{` + tc.fields + `,` + usage + `}`)})
			if err != nil {
				t.Fatal(err)
			}
			if got.LastError != "boom" || got.BackfillFrom == nil || *got.BackfillFrom != "2026-12-09T03:00:00Z" ||
				got.BackfillUntil == nil || *got.BackfillUntil != "2026-12-09T05:00:00Z" {
				t.Fatalf("state = %+v, want the usage fields kept", got)
			}
			if got.AliasSync != nil || !slices.Equal(got.AdminKeyFingerprints, tc.want) {
				t.Fatalf("alias_sync = %+v, fingerprints = %v; want no alias sync result and fingerprints %v", got.AliasSync, got.AdminKeyFingerprints, tc.want)
			}
			if !strings.Contains(logs.String(), "[usage-export]") || strings.Contains(logs.String(), fingerprint) {
				t.Fatalf("logs = %q, want the damage logged without the fingerprint", logs.String())
			}
		})
	}
}

func TestLoadStateRoundTripsTheStatusShape(t *testing.T) {
	ctx := context.Background()
	finished := time.Date(2026, 11, 29, 12, 5, 0, 0, time.UTC)
	bucket := "2026-11-29T03:00:00Z"
	saved := storedState{
		LastFinishedAt: &finished,
		LastSuccessAt:  &finished,
		LastRun: &RunSummary{
			Trigger: TriggerManual, Hours: 7, RowsSent: 12, RowsChanged: 3,
			SkippedKeys: 1, InvalidRows: 1, FirstInvalidBucket: &bucket,
		},
	}
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	store := &stateStore{data: data}
	got, err := loadState(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	status := Status{Running: true, storedState: got}
	if !status.Running || status.LastRun == nil || status.LastRun.RowsSent != 12 ||
		*status.LastRun.FirstInvalidBucket != bucket || !status.LastSuccessAt.Equal(finished) {
		t.Fatalf("status = %+v", status)
	}
	public, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"running":true`, `"last_finished_at":`, `"last_success_at":`, `"last_error":""`, `"first_incomplete_bucket":null`, `"first_skipped_bucket":null`, `"backfill_from":null`} {
		if !strings.Contains(string(public), field) {
			t.Fatalf("status JSON lacks %s: %s", field, public)
		}
	}
}
