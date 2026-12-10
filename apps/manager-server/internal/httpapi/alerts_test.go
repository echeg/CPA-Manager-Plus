package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	alertingsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/alerting"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

const (
	alertsTestBotToken = "123456789:AAH-endpoint_token_0123456789SECRET"
	alertsTestChatID   = "-1001234567890"
)

// telegramStub records every sendMessage call. failWith, when set, is the
// status the stub answers with; its description echoes the token.
type telegramStub struct {
	server *httptest.Server

	mu       sync.Mutex
	paths    []string
	bodies   []map[string]any
	failWith int
}

func newTelegramStub(t *testing.T) *telegramStub {
	t.Helper()
	stub := &telegramStub{}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		stub.mu.Lock()
		stub.paths = append(stub.paths, r.URL.Path)
		stub.bodies = append(stub.bodies, body)
		failWith := stub.failWith
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if failWith != 0 {
			w.WriteHeader(failWith)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found for bot` + alertsTestBotToken + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *telegramStub) calls() ([]string, []map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...), append([]map[string]any(nil), s.bodies...)
}

// newAlertsTestHandler builds the whole app with the Telegram base URL of the
// stub. seed, when not nil, is stored as the alert state before the app (and
// so the alerting service) is built.
func newAlertsTestHandler(t *testing.T, telegramURL string, seed *alertingsvc.State) http.Handler {
	t.Helper()
	handler, _ := newAlertsTestHandlerAt(t, telegramURL, seed)
	return handler
}

// newAlertsTestHandlerAt is newAlertsTestHandler that also returns the
// database path, for tests that tamper with the stored rows.
func newAlertsTestHandlerAt(t *testing.T, telegramURL string, seed *alertingsvc.State) (http.Handler, string) {
	t.Helper()
	cfg := config.Config{
		DBPath:                filepath.Join(t.TempDir(), "usage.sqlite"),
		CORSOrigins:           []string{"*"},
		AlertsTelegramBaseURL: telegramURL,
	}
	db, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	testutil.EnsureAdminCredential(t, db)
	t.Cleanup(func() { _ = db.Close() })
	if seed != nil {
		raw, err := json.Marshal(seed)
		if err != nil {
			t.Fatalf("marshal seed state: %v", err)
		}
		if err := db.Settings.SaveAlertState(context.Background(), raw); err != nil {
			t.Fatalf("seed state: %v", err)
		}
	}
	return New(cfg, db, collector.NewManager(cfg, db)).Handler(), cfg.DBPath
}

func alertsCall(handler http.Handler, method, path, body string, auth bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth {
		req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

// alertsSettingsView mirrors the settings answer field by field; decoding
// refuses unknown fields so a renamed or added field fails the test.
type alertsSettingsView struct {
	Enabled              bool   `json:"enabled"`
	BotTokenSet          bool   `json:"bot_token_set"`
	BotTokenUnreadable   bool   `json:"bot_token_unreadable"`
	ChatID               string `json:"chat_id"`
	Language             string `json:"language"`
	CapacityThreshold    int    `json:"capacity_threshold"`
	ForecastHorizonHours int    `json:"forecast_horizon_hours"`
	DownAfterMinutes     int    `json:"down_after_minutes"`
	FallbackQuietMinutes int    `json:"fallback_quiet_minutes"`
	Kinds                struct {
		Down           bool `json:"down"`
		Capacity       bool `json:"capacity"`
		Forecast       bool `json:"forecast"`
		Fallback       bool `json:"fallback"`
		CPAUnreachable bool `json:"cpa_unreachable"`
	} `json:"kinds"`
	Revision int64 `json:"revision"`
}

type alertsForecastView struct {
	State                    string  `json:"state"`
	EtaMS                    int64   `json:"eta_ms"`
	RemainingWeightedPercent float64 `json:"remaining_weighted_percent"`
	BurnPerHour              float64 `json:"burn_per_hour"`
}

// alertsStatusView is exactly the status contract the panel relies on.
type alertsStatusView struct {
	Firing []struct {
		Key       string         `json:"key"`
		Kind      string         `json:"kind"`
		Severity  string         `json:"severity"`
		FiredAtMS int64          `json:"fired_at_ms"`
		Data      map[string]any `json:"data"`
	} `json:"firing"`
	History []struct {
		AtMS       int64  `json:"at_ms"`
		Key        string `json:"key"`
		Kind       string `json:"kind"`
		Severity   string `json:"severity"`
		Transition string `json:"transition"`
		Sent       bool   `json:"sent"`
		SendError  string `json:"send_error"`
	} `json:"history"`
	Forecast struct {
		Claude alertsForecastView `json:"claude"`
		Codex  alertsForecastView `json:"codex"`
	} `json:"forecast"`
	PendingCount  int    `json:"pending_count"`
	LastPollAtMS  int64  `json:"last_poll_at_ms"`
	LastPollError string `json:"last_poll_error"`
	LastSend      struct {
		AtMS  int64  `json:"at_ms"`
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"last_send"`
}

func decodeStrict(t *testing.T, raw []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

// assertKeys fails unless the JSON object has exactly the wanted keys.
func assertKeys(t *testing.T, where string, raw json.RawMessage, want ...string) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("%s: decode %s: %v", where, raw, err)
	}
	got := make([]string, 0, len(fields))
	for key := range fields {
		got = append(got, key)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s keys = %v, want %v", where, got, want)
	}
	return fields
}

func firstElement(t *testing.T, where string, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		t.Fatalf("%s = %s, want a non-empty array (%v)", where, raw, err)
	}
	return items[0]
}

func TestAlertsEndpointsRequirePanelAuthentication(t *testing.T) {
	handler := newAlertsTestHandler(t, "", nil)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/usage-service/alerts/settings", ""},
		{"PUT", "/usage-service/alerts/settings", `{"enabled":false}`},
		{"POST", "/usage-service/alerts/test", ""},
		{"GET", "/usage-service/alerts/status", ""},
		{"DELETE", "/usage-service/alerts/settings", ""},
		{"GET", "/usage-service/alerts", ""},
	} {
		if res := alertsCall(handler, tc.method, tc.path, tc.body, false); res.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}
}

func TestAlertsEndpointsRejectOtherMethods(t *testing.T) {
	handler := newAlertsTestHandler(t, "", nil)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/usage-service/alerts/settings"},
		{"DELETE", "/usage-service/alerts/settings"},
		{"GET", "/usage-service/alerts/test"},
		{"PUT", "/usage-service/alerts/test"},
		{"POST", "/usage-service/alerts/status"},
		{"PUT", "/usage-service/alerts/status"},
		{"GET", "/usage-service/alerts"},
		{"GET", "/usage-service/alerts/"},
		{"GET", "/usage-service/alerts/other"},
	} {
		if res := alertsCall(handler, tc.method, tc.path, "", true); res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}
}

func TestAlertsSettingsRoundTripNeverReturnsToken(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	handler := newAlertsTestHandler(t, "", nil)

	res := alertsCall(handler, "GET", "/usage-service/alerts/settings", "", true)
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("get: %d %q %s", res.Code, res.Header().Get("Cache-Control"), res.Body.String())
	}
	var defaults alertsSettingsView
	decodeStrict(t, res.Body.Bytes(), &defaults)
	if defaults.Enabled || defaults.BotTokenSet || defaults.BotTokenUnreadable || defaults.ChatID != "" ||
		defaults.Language != "ru" || defaults.CapacityThreshold != 1 || defaults.ForecastHorizonHours != 12 ||
		defaults.DownAfterMinutes != 5 || defaults.FallbackQuietMinutes != 15 || !defaults.Kinds.Down ||
		!defaults.Kinds.Capacity || !defaults.Kinds.Forecast || !defaults.Kinds.Fallback || !defaults.Kinds.CPAUnreachable {
		t.Fatalf("defaults = %+v", defaults)
	}

	body := `{"enabled":true,"bot_token":"` + alertsTestBotToken + `","chat_id":"` + alertsTestChatID + `",
		"language":"en","capacity_threshold":2,"forecast_horizon_hours":24,"down_after_minutes":10,
		"fallback_quiet_minutes":30,"kinds":{"down":true,"capacity":true,"forecast":false,"fallback":true,"cpa_unreachable":false},
		"revision":` + jsonInt(defaults.Revision) + `}`
	res = alertsCall(handler, "PUT", "/usage-service/alerts/settings", body, true)
	if res.Code != http.StatusOK {
		t.Fatalf("put: %d %s", res.Code, res.Body.String())
	}
	var saved alertsSettingsView
	decodeStrict(t, res.Body.Bytes(), &saved)
	if !saved.Enabled || !saved.BotTokenSet || saved.ChatID != alertsTestChatID || saved.Language != "en" ||
		saved.CapacityThreshold != 2 || saved.ForecastHorizonHours != 24 || saved.DownAfterMinutes != 10 ||
		saved.FallbackQuietMinutes != 30 || saved.Kinds.Forecast || saved.Kinds.CPAUnreachable || !saved.Kinds.Down ||
		saved.Revision != defaults.Revision+1 {
		t.Fatalf("saved = %+v", saved)
	}
	putBody := res.Body.String()

	res = alertsCall(handler, "GET", "/usage-service/alerts/settings", "", true)
	var reread alertsSettingsView
	decodeStrict(t, res.Body.Bytes(), &reread)
	if reread != saved {
		t.Fatalf("reread = %+v, want %+v", reread, saved)
	}

	// An empty token keeps the stored one; clearing removes it (and so
	// needs alerts off).
	keep := `{"enabled":true,"chat_id":"` + alertsTestChatID + `","revision":` + jsonInt(saved.Revision) + `}`
	res = alertsCall(handler, "PUT", "/usage-service/alerts/settings", keep, true)
	var kept alertsSettingsView
	decodeStrict(t, res.Body.Bytes(), &kept)
	if res.Code != http.StatusOK || !kept.BotTokenSet {
		t.Fatalf("keep: %d %s", res.Code, res.Body.String())
	}
	clear := `{"enabled":false,"clear_bot_token":true,"revision":` + jsonInt(kept.Revision) + `}`
	res = alertsCall(handler, "PUT", "/usage-service/alerts/settings", clear, true)
	var cleared alertsSettingsView
	decodeStrict(t, res.Body.Bytes(), &cleared)
	if res.Code != http.StatusOK || cleared.BotTokenSet || cleared.Enabled {
		t.Fatalf("clear: %d %s", res.Code, res.Body.String())
	}

	testutil.AssertNoSecrets(t, []string{putBody, reread.ChatID, res.Body.String(), logs.String()}, alertsTestBotToken)
}

func TestAlertsSettingsValidationAndConflictCodes(t *testing.T) {
	handler := newAlertsTestHandler(t, "", nil)
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"not an object", `null`, http.StatusBadRequest, "invalid_request"},
		{"trailing data", `{"enabled":false}{}`, http.StatusBadRequest, "invalid_request"},
		{"malformed", `{"enabled":`, http.StatusBadRequest, "invalid_request"},
		{"enable without token", `{"enabled":true,"chat_id":"` + alertsTestChatID + `"}`, http.StatusBadRequest, alertingsvc.CodeBotTokenRequired},
		{"enable without chat", `{"enabled":true,"bot_token":"` + alertsTestBotToken + `"}`, http.StatusBadRequest, alertingsvc.CodeChatIDRequired},
		{"bad token", `{"bot_token":"not a token"}`, http.StatusBadRequest, alertingsvc.CodeBotTokenInvalid},
		{"token conflict", `{"bot_token":"` + alertsTestBotToken + `","clear_bot_token":true}`, http.StatusBadRequest, alertingsvc.CodeBotTokenConflict},
		{"bad chat", `{"chat_id":"chat"}`, http.StatusBadRequest, alertingsvc.CodeChatIDInvalid},
		{"bad language", `{"language":"de"}`, http.StatusBadRequest, alertingsvc.CodeLanguageInvalid},
		{"bad threshold", `{"capacity_threshold":51}`, http.StatusBadRequest, alertingsvc.CodeCapacityThresholdInvalid},
		{"bad horizon", `{"forecast_horizon_hours":0}`, http.StatusBadRequest, alertingsvc.CodeForecastHorizonInvalid},
		{"bad down delay", `{"down_after_minutes":61}`, http.StatusBadRequest, alertingsvc.CodeDownAfterInvalid},
		{"bad quiet window", `{"fallback_quiet_minutes":241}`, http.StatusBadRequest, alertingsvc.CodeFallbackQuietInvalid},
		{"stale revision", `{"enabled":false,"revision":7}`, http.StatusConflict, "settings_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := alertsCall(handler, "PUT", "/usage-service/alerts/settings", tc.body, true)
			var got struct{ Error, Code string }
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %s: %v", res.Body.String(), err)
			}
			if res.Code != tc.status || got.Code != tc.code || got.Error == "" {
				t.Fatalf("%d %+v, want %d %q", res.Code, got, tc.status, tc.code)
			}
			testutil.AssertNoSecrets(t, []string{res.Body.String()}, alertsTestBotToken)
		})
	}
}

func TestAlertsTestSendReachesTelegram(t *testing.T) {
	logs := testutil.CaptureLogs(t)
	stub := newTelegramStub(t)
	handler := newAlertsTestHandler(t, stub.server.URL, nil)

	// Without a token or chat id the test send is refused before any call.
	res := alertsCall(handler, "POST", "/usage-service/alerts/test", "", true)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), alertingsvc.CodeBotTokenRequired) {
		t.Fatalf("unconfigured test: %d %s", res.Code, res.Body.String())
	}
	if paths, _ := stub.calls(); len(paths) != 0 {
		t.Fatalf("telegram called without a token: %v", paths)
	}

	// The test send works while alerts are disabled.
	save := `{"enabled":false,"bot_token":"` + alertsTestBotToken + `","chat_id":"` + alertsTestChatID + `","language":"en"}`
	if res := alertsCall(handler, "PUT", "/usage-service/alerts/settings", save, true); res.Code != http.StatusOK {
		t.Fatalf("put: %d %s", res.Code, res.Body.String())
	}
	if res := alertsCall(handler, "POST", "/usage-service/alerts/test", `{"extra":1}{}`, true); res.Code != http.StatusBadRequest {
		t.Fatalf("test with trailing data: %d %s", res.Code, res.Body.String())
	}

	res = alertsCall(handler, "POST", "/usage-service/alerts/test", "", true)
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("test: %d %s", res.Code, res.Body.String())
	}
	var ok struct {
		OK bool `json:"ok"`
	}
	decodeStrict(t, res.Body.Bytes(), &ok)
	if !ok.OK {
		t.Fatalf("test answer = %s", res.Body.String())
	}
	okBody := res.Body.String()
	paths, bodies := stub.calls()
	if len(paths) != 1 || paths[0] != "/bot"+alertsTestBotToken+"/sendMessage" {
		t.Fatalf("telegram paths = %v", paths)
	}
	if bodies[0]["chat_id"] != alertsTestChatID || bodies[0]["parse_mode"] != "HTML" || bodies[0]["text"] == "" {
		t.Fatalf("telegram body = %v", bodies[0])
	}

	res = alertsCall(handler, "GET", "/usage-service/alerts/status", "", true)
	var status alertsStatusView
	decodeStrict(t, res.Body.Bytes(), &status)
	if !status.LastSend.OK || status.LastSend.AtMS == 0 || status.LastSend.Error != "" {
		t.Fatalf("last send after success = %+v", status.LastSend)
	}

	// A refused send answers 502 with a redacted error: the description
	// that echoes the token never reaches the panel or the logs.
	stub.mu.Lock()
	stub.failWith = http.StatusBadRequest
	stub.mu.Unlock()
	res = alertsCall(handler, "POST", "/usage-service/alerts/test", "{}", true)
	var failed struct{ Error, Code string }
	if err := json.Unmarshal(res.Body.Bytes(), &failed); err != nil {
		t.Fatalf("decode %s: %v", res.Body.String(), err)
	}
	if res.Code != http.StatusBadGateway || failed.Code != "send_failed" || !strings.Contains(failed.Error, "chat not found") {
		t.Fatalf("failed test: %d %s", res.Code, res.Body.String())
	}
	failBody := res.Body.String()
	res = alertsCall(handler, "GET", "/usage-service/alerts/status", "", true)
	decodeStrict(t, res.Body.Bytes(), &status)
	if status.LastSend.OK || status.LastSend.Error == "" {
		t.Fatalf("last send after failure = %+v", status.LastSend)
	}

	testutil.AssertNoSecrets(t, []string{okBody, failBody, res.Body.String(), logs.String()}, alertsTestBotToken)
}

func TestAlertsStatusFields(t *testing.T) {
	seed := &alertingsvc.State{
		Firing: []alertingsvc.FiringCondition{{
			Key: "capacity:claude", Kind: alertingsvc.KindCapacity, Severity: "critical", FiredAtMS: 1_000,
			Data: alertingsvc.AlertData{Provider: "claude", Available: 0, Total: 7},
		}},
		History: []alertingsvc.HistoryEntry{
			{ID: 1, AtMS: 900, Key: "capacity:claude", Kind: alertingsvc.KindCapacity, Severity: "warning", Transition: "fired", Sent: true},
			{ID: 2, AtMS: 1_000, Key: "capacity:claude", Kind: alertingsvc.KindCapacity, Severity: "critical", Transition: "escalated", SendError: "telegram: status 502"},
		},
		NextID: 3,
	}
	handler := newAlertsTestHandler(t, "", seed)

	res := alertsCall(handler, "GET", "/usage-service/alerts/status", "", true)
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status: %d %s", res.Code, res.Body.String())
	}
	raw := res.Body.Bytes()

	top := assertKeys(t, "status", raw, "firing", "history", "forecast", "pending_count", "last_poll_at_ms", "last_poll_error", "last_send")
	assertKeys(t, "firing[0]", firstElement(t, "firing", top["firing"]), "key", "kind", "severity", "fired_at_ms", "data")
	assertKeys(t, "history[0]", firstElement(t, "history", top["history"]), "at_ms", "key", "kind", "severity", "transition", "sent", "send_error")
	forecast := assertKeys(t, "forecast", top["forecast"], "claude", "codex")
	for _, provider := range []string{"claude", "codex"} {
		assertKeys(t, "forecast."+provider, forecast[provider], "state", "eta_ms", "remaining_weighted_percent", "burn_per_hour")
	}
	assertKeys(t, "last_send", top["last_send"], "at_ms", "ok", "error")

	var status alertsStatusView
	decodeStrict(t, raw, &status)
	if len(status.Firing) != 1 || status.Firing[0].Key != "capacity:claude" || status.Firing[0].Severity != "critical" ||
		status.Firing[0].FiredAtMS != 1_000 || status.Firing[0].Data["total"] != float64(7) {
		t.Fatalf("firing = %+v", status.Firing)
	}
	// History is newest first.
	if len(status.History) != 2 || status.History[0].Transition != "escalated" || status.History[0].SendError == "" ||
		status.History[1].Transition != "fired" || !status.History[1].Sent || status.History[1].AtMS != 900 {
		t.Fatalf("history = %+v", status.History)
	}
	if status.Forecast.Claude.State != alertingsvc.ForecastInsufficientData || status.Forecast.Codex.State != alertingsvc.ForecastInsufficientData {
		t.Fatalf("forecast = %+v", status.Forecast)
	}
	if status.PendingCount != 0 || status.LastPollAtMS != 0 || status.LastSend.AtMS != 0 {
		t.Fatalf("status = %+v", status)
	}
}

func jsonInt(v int64) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestAlertsRejectOversizedBodies(t *testing.T) {
	testutil.CaptureLogs(t)
	stub := newTelegramStub(t)
	handler := newAlertsTestHandler(t, stub.server.URL, nil)

	big := `{"chat_id":"` + strings.Repeat("1", 20<<10) + `"}`
	res := alertsCall(handler, "PUT", "/usage-service/alerts/settings", big, true)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_request"`) {
		t.Fatalf("oversized settings: %d %s", res.Code, res.Body.String())
	}
	res = alertsCall(handler, "POST", "/usage-service/alerts/test", `{"x":"`+strings.Repeat("a", 2<<10)+`"}`, true)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_request"`) {
		t.Fatalf("oversized test body: %d %s", res.Code, res.Body.String())
	}
	if paths, _ := stub.calls(); len(paths) != 0 {
		t.Fatalf("telegram called on a rejected request: %v", paths)
	}
}

func TestAlertsStorageFailureAnswers503(t *testing.T) {
	testutil.CaptureLogs(t)
	stub := newTelegramStub(t)
	handler, dbPath := newAlertsTestHandlerAt(t, stub.server.URL, nil)

	// An unreadable settings row makes every settings read fail.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec(`insert into settings(key, value, updated_at_ms) values('alerts_settings_v1', '{broken', 0)`); err != nil {
		t.Fatalf("corrupt the settings: %v", err)
	}

	for _, call := range []struct{ method, path, body string }{
		{"GET", "/usage-service/alerts/settings", ""},
		{"PUT", "/usage-service/alerts/settings", `{"enabled":false}`},
		{"POST", "/usage-service/alerts/test", ""},
	} {
		res := alertsCall(handler, call.method, call.path, call.body, true)
		if res.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: %d %s, want 503", call.method, call.path, res.Code, res.Body.String())
		}
		// The internal error stays in the log, not in the answer.
		if body := res.Body.String(); strings.Contains(body, "invalid character") || strings.Contains(body, "alerts_settings") {
			t.Fatalf("%s %s leaked the storage error: %s", call.method, call.path, body)
		}
	}
	if paths, _ := stub.calls(); len(paths) != 0 {
		t.Fatalf("telegram called without readable settings: %v", paths)
	}
}
