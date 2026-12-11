package usageexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	adminauthsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/adminauth"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
	usageexportsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/usageexport"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

const testServiceKey = "svc-secret-key-0123456789"

// gatedAnalytics blocks every call until release is closed or the run is
// cancelled; entered is signalled by the first call.
type gatedAnalytics struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGatedAnalytics() *gatedAnalytics {
	return &gatedAnalytics{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *gatedAnalytics) Analytics(ctx context.Context, _ monitoring.Request) (monitoring.Response, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-ctx.Done():
		return monitoring.Response{}, ctx.Err()
	}
	return monitoring.Response{}, nil
}

func (g *gatedAnalytics) open() { g.once.Do(func() { close(g.release) }) }

// receiverAliasPath is the receiver's alias endpoint.
const receiverAliasPath = "/api/service/gateway-key-aliases"

// newReceiver is a receiver with no cursor that acknowledges every upload and
// answers its checkpoint as the cursor, as the real receiver does. An alias
// snapshot is answered as fully stored.
func newReceiver(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == receiverAliasPath {
			if r.Method != http.MethodPut {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var snapshot struct {
				Aliases []json.RawMessage `json:"aliases"`
			}
			_ = json.NewDecoder(r.Body).Decode(&snapshot)
			_ = json.NewEncoder(w).Encode(map[string]any{"stored": len(snapshot.Aliases), "removed": 0, "rejected": 0, "stale": false})
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"source": r.URL.Query().Get("source"), "latestBucket": nil, "lastUploadAt": nil})
			return
		}
		var upload struct {
			Source     string  `json:"source"`
			Checkpoint *string `json:"checkpoint"`
			Buckets    []struct {
				Keys []struct {
					Models []json.RawMessage `json:"models"`
				} `json:"keys"`
			} `json:"buckets"`
		}
		_ = json.NewDecoder(r.Body).Decode(&upload)
		rows := 0
		for _, bucket := range upload.Buckets {
			for _, key := range bucket.Keys {
				rows += len(key.Models)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "source": upload.Source, "rowsReceived": rows, "rowsChanged": 0, "latestBucket": upload.Checkpoint})
	}))
	t.Cleanup(server.Close)
	return server
}

type fixture struct {
	handler   *Handler
	service   *usageexportsvc.Service
	analytics *gatedAnalytics
	receiver  *httptest.Server
	// state writes the stored status blob, to seed a previous run.
	state interface {
		SaveUsageExportState(ctx context.Context, data []byte) error
	}
	// aliases is the alias table the run's alias sync reads.
	aliases interface {
		UpsertAPIKeyAliases(ctx context.Context, aliases []model.APIKeyAlias) error
	}
}

// fixtureClientKey is the one configured client key the alias sync's
// credential filter checks the aliases against.
const fixtureClientKey = "sk-fixture-client-key-0001"

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cfg := testutil.NewConfig(t)
	st := testutil.NewStore(t, cfg)
	analytics := newGatedAnalytics()
	// Wired as in app.Context, with the client keys of CPA stubbed.
	service := usageexportsvc.New(st.Settings, analytics).WithAliasSync(st, func(context.Context) (usageexportsvc.CPAKeys, error) {
		return usageexportsvc.CPAKeys{ClientKeys: []string{fixtureClientKey}, ManagementKey: "fixture-management-key"}, nil
	})
	t.Cleanup(func() {
		analytics.open()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := service.StopAndWait(ctx); err != nil {
			t.Errorf("stop: %v", err)
		}
	})
	return &fixture{
		handler: &Handler{App: &app.Context{
			Config:             cfg,
			AdminAuthService:   adminauthsvc.New(cfg, st),
			UsageExportService: service,
		}},
		service:   service,
		analytics: analytics,
		receiver:  newReceiver(t),
		state:     st.Settings,
		aliases:   st,
	}
}

func (f *fixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	res := httptest.NewRecorder()
	f.handler.Handle(res, req)
	return res
}

// configure saves an enabled export pointing at the fake receiver.
func (f *fixture) configure(t *testing.T) {
	t.Helper()
	body := `{"enabled":true,"receiver_base_url":"` + f.receiver.URL + `","service_key":"` + testServiceKey + `","source":"cpa-test","interval_minutes":5}`
	res := f.do(t, http.MethodPut, "/usage-service/usage-export", body)
	if res.Code != http.StatusOK {
		t.Fatalf("configure: %d %s", res.Code, res.Body.String())
	}
}

type answer struct {
	Settings usageexportsvc.SettingsView `json:"settings"`
	Status   usageexportsvc.Status       `json:"status"`
}

func decodeAnswer(t *testing.T, res *httptest.ResponseRecorder) answer {
	t.Helper()
	var out answer
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", res.Body.String(), err)
	}
	return out
}

func decodeError(t *testing.T, res *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var out struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode error %q: %v", res.Body.String(), err)
	}
	return out.Code, out.Error
}

func waitIdle(t *testing.T, service *usageexportsvc.Service) usageexportsvc.Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, err := service.Status(context.Background())
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if !status.Running {
			return status
		}
		runtime.Gosched()
	}
	t.Fatal("the run did not finish")
	return usageexportsvc.Status{}
}

func TestSaveThenGetShowsConfiguredKeyWithoutTheKey(t *testing.T) {
	f := newFixture(t)
	res := f.do(t, http.MethodPut, "/usage-service/usage-export",
		`{"enabled":true,"receiver_base_url":"`+f.receiver.URL+`","service_key":"`+testServiceKey+`","source":"cpa-test","interval_minutes":7}`)
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("put: %d %q %s", res.Code, res.Header().Get("Cache-Control"), res.Body.String())
	}
	if strings.Contains(res.Body.String(), testServiceKey) {
		t.Fatalf("put answer carries the key: %s", res.Body.String())
	}

	res = f.do(t, http.MethodGet, "/usage-service/usage-export", "")
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("get: %d %s", res.Code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), testServiceKey) || strings.Contains(res.Body.String(), `"service_key"`) {
		t.Fatalf("get answer carries the key: %s", res.Body.String())
	}
	got := decodeAnswer(t, res)
	if !got.Settings.Enabled || !got.Settings.ServiceKeyConfigured || got.Settings.ServiceKeyUnreadable ||
		got.Settings.ReceiverBaseURL != f.receiver.URL || got.Settings.Source != "cpa-test" || got.Settings.IntervalMinutes != 7 {
		t.Fatalf("settings = %+v", got.Settings)
	}
	if got.Status.Running || got.Status.LastRun != nil || got.Status.LastError != "" {
		t.Fatalf("status = %+v", got.Status)
	}
}

func TestSaveRejectsBadInput(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name, body, code string
	}{
		{"malformed json", `{"enabled":`, codeInvalidRequest},
		{"bad url", `{"receiver_base_url":"ftp://example.com"}`, usageexportsvc.CodeReceiverURLInvalid},
		{"bad source", `{"source":"Bad Source!"}`, usageexportsvc.CodeSourceInvalid},
		{"interval out of range", `{"interval_minutes":61}`, usageexportsvc.CodeIntervalInvalid},
		{"enable without key", `{"enabled":true,"receiver_base_url":"https://billing.example.com","source":"cpa"}`, usageexportsvc.CodeServiceKeyRequired},
		{"key and clear", `{"service_key":"k","clear_service_key":true}`, usageexportsvc.CodeServiceKeyConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.do(t, http.MethodPut, "/usage-service/usage-export", tc.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d %s", res.Code, res.Body.String())
			}
			if code, _ := decodeError(t, res); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestSaveChangedOriginWithoutKeyIsRejected(t *testing.T) {
	f := newFixture(t)
	f.configure(t)

	res := f.do(t, http.MethodPut, "/usage-service/usage-export",
		`{"enabled":true,"receiver_base_url":"https://billing.example.com","source":"cpa-test"}`)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d %s", res.Code, res.Body.String())
	}
	code, message := decodeError(t, res)
	if code != usageexportsvc.CodeServiceKeyRequiredForNewReceiver || message != usageexportsvc.ErrServiceKeyRequiredForNewReceiver.Error() {
		t.Fatalf("error = %q %q", code, message)
	}

	// The stored settings are unchanged.
	got := decodeAnswer(t, f.do(t, http.MethodGet, "/usage-service/usage-export", ""))
	if got.Settings.ReceiverBaseURL != f.receiver.URL || !got.Settings.ServiceKeyConfigured {
		t.Fatalf("settings = %+v", got.Settings)
	}
}

// TestSaveOnAStaleRevisionIsConflict covers a save based on settings another
// save changed since: it answers 409 and changes nothing.
func TestSaveOnAStaleRevisionIsConflict(t *testing.T) {
	f := newFixture(t)
	f.configure(t)
	opened := decodeAnswer(t, f.do(t, http.MethodGet, "/usage-service/usage-export", "")).Settings.Revision

	body := func(enabled bool, interval int, revision int64) string {
		return fmt.Sprintf(`{"enabled":%t,"receiver_base_url":%q,"source":"cpa-test","interval_minutes":%d,"revision":%d}`,
			enabled, f.receiver.URL, interval, revision)
	}
	res := f.do(t, http.MethodPut, "/usage-service/usage-export", body(false, 5, opened))
	if res.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", res.Code, res.Body.String())
	}
	saved := decodeAnswer(t, res).Settings
	if saved.Revision != opened+1 {
		t.Fatalf("revision after the save = %d, want %d", saved.Revision, opened+1)
	}

	res = f.do(t, http.MethodPut, "/usage-service/usage-export", body(true, 30, opened))
	if res.Code != http.StatusConflict {
		t.Fatalf("stale save: %d %s", res.Code, res.Body.String())
	}
	if code, _ := decodeError(t, res); code != codeSettingsChanged {
		t.Fatalf("code = %q, want %q", code, codeSettingsChanged)
	}
	got := decodeAnswer(t, f.do(t, http.MethodGet, "/usage-service/usage-export", "")).Settings
	if got.Enabled || got.IntervalMinutes != 5 || got.Revision != saved.Revision {
		t.Fatalf("a refused save changed the settings: %+v", got)
	}
}

func TestRunAnswersAcceptedAndRejectsASecondRun(t *testing.T) {
	f := newFixture(t)
	f.configure(t)

	res := f.do(t, http.MethodPost, "/usage-service/usage-export/run", "")
	if res.Code != http.StatusAccepted || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("run: %d %s", res.Code, res.Body.String())
	}
	if got := decodeAnswer(t, res); !got.Status.Running {
		t.Fatalf("status = %+v, want running", got.Status)
	}
	<-f.analytics.entered

	res = f.do(t, http.MethodPost, "/usage-service/usage-export/run", `{"from":""}`)
	if res.Code != http.StatusConflict {
		t.Fatalf("second run: %d %s", res.Code, res.Body.String())
	}
	if code, _ := decodeError(t, res); code != codeRunInProgress {
		t.Fatalf("code = %q", code)
	}

	f.analytics.open()
	status := waitIdle(t, f.service)
	if status.LastRun == nil || status.LastRun.Trigger != usageexportsvc.TriggerManual || status.LastError != "" {
		t.Fatalf("status = %+v", status)
	}
}

func TestRunRejectsBadStartHourAndUnconfiguredReceiver(t *testing.T) {
	f := newFixture(t)

	res := f.do(t, http.MethodPost, "/usage-service/usage-export/run", "")
	if res.Code != http.StatusConflict {
		t.Fatalf("unconfigured: %d %s", res.Code, res.Body.String())
	}
	if code, _ := decodeError(t, res); code != codeNotConfigured {
		t.Fatalf("code = %q", code)
	}

	f.configure(t)
	future := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Hour).Format(time.RFC3339)
	for _, tc := range []struct{ name, body, code string }{
		{"malformed json", `{"from":`, codeInvalidRequest},
		{"malformed from", `{"from":"yesterday"}`, codeFromMalformed},
		{"not hour aligned", `{"from":"2026-11-01T00:30:00Z"}`, codeFromMalformed},
		{"future", `{"from":"` + future + `"}`, codeFromInFuture},
		{"too old", `{"from":"2000-01-01T00:00:00Z"}`, codeFromTooOld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.do(t, http.MethodPost, "/usage-service/usage-export/run", tc.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d %s", res.Code, res.Body.String())
			}
			if code, _ := decodeError(t, res); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestRunWhileStoppingIsConflict(t *testing.T) {
	f := newFixture(t)
	f.configure(t)
	if err := f.service.StopAndWait(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	res := f.do(t, http.MethodPost, "/usage-service/usage-export/run", "")
	if res.Code != http.StatusConflict {
		t.Fatalf("status = %d %s", res.Code, res.Body.String())
	}
	if code, _ := decodeError(t, res); code != codeStopping {
		t.Fatalf("code = %q", code)
	}
}

// TestBodiesMustBeOneJSONObject covers bodies that are not exactly one JSON
// object: they are refused before the settings change or a run starts.
func TestBodiesMustBeOneJSONObject(t *testing.T) {
	f := newFixture(t)
	f.configure(t)
	before := decodeAnswer(t, f.do(t, http.MethodGet, "/usage-service/usage-export", ""))
	for _, tc := range []struct{ name, method, path, body string }{
		{"settings null", http.MethodPut, "/usage-service/usage-export", `null`},
		{"settings array", http.MethodPut, "/usage-service/usage-export", `[]`},
		{"settings empty", http.MethodPut, "/usage-service/usage-export", ``},
		{"settings trailing garbage", http.MethodPut, "/usage-service/usage-export", `{"enabled":false} garbage`},
		{"settings second object", http.MethodPut, "/usage-service/usage-export", `{"enabled":false}{"enabled":true}`},
		{"run null", http.MethodPost, "/usage-service/usage-export/run", `null`},
		{"run trailing garbage", http.MethodPost, "/usage-service/usage-export/run", `{} {`},
		{"run trailing oversized", http.MethodPost, "/usage-service/usage-export/run", `{}` + strings.Repeat(" ", runBodyLimit) + `x`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.do(t, tc.method, tc.path, tc.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d %s", res.Code, res.Body.String())
			}
			if code, _ := decodeError(t, res); code != codeInvalidRequest {
				t.Fatalf("code = %q, want %q", code, codeInvalidRequest)
			}
		})
	}
	after := decodeAnswer(t, f.do(t, http.MethodGet, "/usage-service/usage-export", ""))
	if after.Settings != before.Settings || after.Status.Running || after.Status.LastRun != nil {
		t.Fatalf("a refused body changed something: before %+v, after %+v", before, after)
	}

	res := f.do(t, http.MethodPut, "/usage-service/usage-export", "  "+`{"enabled":false,"receiver_base_url":"`+f.receiver.URL+`","source":"cpa-test"}`+"\n")
	if res.Code != http.StatusOK {
		t.Fatalf("a padded object was refused: %d %s", res.Code, res.Body.String())
	}
}

func TestOversizedBodiesAreRejected(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct{ name, method, path, body string }{
		{"settings", http.MethodPut, "/usage-service/usage-export", `{"source":"` + strings.Repeat("a", settingsBodyLimit) + `"}`},
		{"run", http.MethodPost, "/usage-service/usage-export/run", `{"from":"` + strings.Repeat("a", runBodyLimit) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.do(t, tc.method, tc.path, tc.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d %s", res.Code, res.Body.String())
			}
			if code, _ := decodeError(t, res); code != codeInvalidRequest {
				t.Fatalf("code = %q, want %q", code, codeInvalidRequest)
			}
		})
	}
	if got := decodeAnswer(t, f.do(t, http.MethodGet, "/usage-service/usage-export", "")); got.Settings.Source != "" {
		t.Fatalf("an oversized settings body was saved: %+v", got.Settings)
	}
}

// failingStore is a settings store whose reads fail; settingsErr fails the
// settings methods and stateErr the status methods.
type failingStore struct {
	settingsErr error
	stateErr    error
}

func (s failingStore) LoadUsageExportSettings(context.Context) (model.UsageExportSettings, bool, error) {
	return model.UsageExportSettings{}, false, s.settingsErr
}
func (s failingStore) SaveUsageExportSettings(context.Context, model.UsageExportSettings) error {
	return s.settingsErr
}
func (s failingStore) LoadUsageExportState(context.Context) ([]byte, error) { return nil, s.stateErr }
func (s failingStore) SaveUsageExportState(context.Context, []byte) error   { return s.stateErr }

func TestStorageFailuresAnswerServiceUnavailable(t *testing.T) {
	const detail = "disk I/O error at /var/lib/cpamp/manager.sqlite"
	storageErr := errors.New(detail)
	for _, tc := range []struct {
		name         string
		store        failingStore
		method, path string
		body         string
	}{
		{"settings read", failingStore{settingsErr: storageErr}, http.MethodGet, "/usage-service/usage-export", ""},
		{"status read", failingStore{stateErr: storageErr}, http.MethodGet, "/usage-service/usage-export", ""},
		{"settings save", failingStore{settingsErr: storageErr}, http.MethodPut, "/usage-service/usage-export", `{"enabled":false}`},
		{"run", failingStore{settingsErr: storageErr}, http.MethodPost, "/usage-service/usage-export/run", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			service := usageexportsvc.New(tc.store, f.analytics)
			t.Cleanup(func() { _ = service.StopAndWait(context.Background()) })
			f.handler.App.UsageExportService = service

			res := f.do(t, tc.method, tc.path, tc.body)
			if res.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d %s", res.Code, res.Body.String())
			}
			if strings.Contains(res.Body.String(), detail) {
				t.Fatalf("the answer leaks the storage error: %q", res.Body.String())
			}
		})
	}
}

func TestUnknownMethodOrSuffixAndMissingService(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, "/usage-service/usage-export"},
		{http.MethodGet, "/usage-service/usage-export/run"},
		{http.MethodGet, "/usage-service/usage-export/"},
		{http.MethodPost, "/usage-service/usage-export/other"},
	} {
		if res := f.do(t, tc.method, tc.path, ""); res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d", tc.method, tc.path, res.Code)
		}
	}

	f.handler.App.UsageExportService = nil
	if res := f.do(t, http.MethodGet, "/usage-service/usage-export", ""); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing service: %d", res.Code)
	}
}

// statusMember returns the raw JSON of one member of the answer's status.
func statusMember(t *testing.T, res *httptest.ResponseRecorder, name string) string {
	t.Helper()
	var out struct {
		Status map[string]json.RawMessage `json:"status"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", res.Body.String(), err)
	}
	raw, ok := out.Status[name]
	if !ok {
		t.Fatalf("status has no %q member: %s", name, res.Body.String())
	}
	return string(raw)
}

func TestGetShowsTheStoredAliasSync(t *testing.T) {
	f := newFixture(t)
	f.configure(t)
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	seeded := usageexportsvc.AliasSyncStatus{
		Outcome:         usageexportsvc.AliasOutcomeWarning,
		Code:            "not_supported",
		At:              at,
		Sent:            0,
		Filtered:        1,
		ReceiverBaseURL: f.receiver.URL,
		Source:          "cpa-test",
	}
	blob, err := json.Marshal(map[string]any{"last_error": "", "alias_sync": seeded})
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	if err := f.state.SaveUsageExportState(context.Background(), blob); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	res := f.do(t, http.MethodGet, "/usage-service/usage-export", "")
	if res.Code != http.StatusOK {
		t.Fatalf("get: %d %s", res.Code, res.Body.String())
	}
	got := decodeAnswer(t, res).Status.AliasSync
	if got == nil || *got != seeded {
		t.Fatalf("status.alias_sync = %+v, want %+v", got, seeded)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(statusMember(t, res, "alias_sync")), &fields); err != nil {
		t.Fatalf("decode alias_sync: %v", err)
	}
	if fields["outcome"] != "warning" || fields["code"] != "not_supported" || fields["at"] != "2026-12-10T10:00:00Z" ||
		fields["filtered"] != float64(1) || fields["source"] != "cpa-test" {
		t.Fatalf("status.alias_sync = %v", fields)
	}
}

func TestGetAnswersNullAliasSyncForAnOldStatus(t *testing.T) {
	f := newFixture(t)
	f.configure(t)
	blob := `{"last_finished_at":"2026-12-10T09:00:00Z","last_success_at":"2026-12-10T09:00:00Z","last_error":"","last_run":null,"backfill_from":null}`
	if err := f.state.SaveUsageExportState(context.Background(), []byte(blob)); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	res := f.do(t, http.MethodGet, "/usage-service/usage-export", "")
	if res.Code != http.StatusOK {
		t.Fatalf("get: %d %s", res.Code, res.Body.String())
	}
	if got := statusMember(t, res, "alias_sync"); got != "null" {
		t.Fatalf("status.alias_sync = %s, want null", got)
	}
	if decodeAnswer(t, res).Status.LastSuccessAt == nil {
		t.Fatalf("the old status lost last_success_at: %s", res.Body.String())
	}
}

// TestRunSyncsTheStoredAliases runs the export over the real alias table: the
// plain alias reaches the receiver, the pasted key is filtered, and the
// result comes back under status.alias_sync.
func TestRunSyncsTheStoredAliases(t *testing.T) {
	f := newFixture(t)
	f.configure(t)
	if err := f.aliases.UpsertAPIKeyAliases(context.Background(), []model.APIKeyAlias{
		{APIKeyHash: strings.Repeat("a", 64), Alias: "Team A"},
		{APIKeyHash: strings.Repeat("b", 64), Alias: "copy of " + fixtureClientKey},
	}); err != nil {
		t.Fatalf("seed aliases: %v", err)
	}
	f.analytics.open()

	if res := f.do(t, http.MethodPost, "/usage-service/usage-export/run", ""); res.Code != http.StatusAccepted {
		t.Fatalf("run: %d %s", res.Code, res.Body.String())
	}
	waitIdle(t, f.service)

	res := f.do(t, http.MethodGet, "/usage-service/usage-export", "")
	if res.Code != http.StatusOK {
		t.Fatalf("get: %d %s", res.Code, res.Body.String())
	}
	got := decodeAnswer(t, res).Status.AliasSync
	// The receiver answers stored = the number of aliases it got.
	if got == nil || got.Outcome != usageexportsvc.AliasOutcomeOK || got.Code != "" || got.Sent != 1 ||
		got.Filtered != 1 || got.Stored != 1 || got.ReceiverBaseURL != f.receiver.URL || got.Source != "cpa-test" {
		t.Fatalf("status.alias_sync = %+v", got)
	}
}
