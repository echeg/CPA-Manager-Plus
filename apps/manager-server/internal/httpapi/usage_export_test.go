package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

func TestUsageExportEndpointsRequirePanelAuthentication(t *testing.T) {
	handler := newTestHandler(t, "", false)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/usage-service/usage-export", ""},
		{"PUT", "/usage-service/usage-export", `{"enabled":false}`},
		{"POST", "/usage-service/usage-export/run", ""},
		{"DELETE", "/usage-service/usage-export", ""},
		{"GET", "/usage-service/usage-export/other", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}
}

func TestUsageExportEndpointsAreRegistered(t *testing.T) {
	handler := newTestHandler(t, "", false)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	res := call("GET", "/usage-service/usage-export", "")
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("get: %d %q %s", res.Code, res.Header().Get("Cache-Control"), res.Body.String())
	}
	var got struct {
		Settings struct {
			Enabled              bool   `json:"enabled"`
			ReceiverBaseURL      string `json:"receiver_base_url"`
			ServiceKeyConfigured bool   `json:"service_key_configured"`
			ServiceKeyUnreadable bool   `json:"service_key_unreadable"`
			Source               string `json:"source"`
			IntervalMinutes      int    `json:"interval_minutes"`
		} `json:"settings"`
		Status struct {
			Running        bool    `json:"running"`
			LastFinishedAt *string `json:"last_finished_at"`
			LastSuccessAt  *string `json:"last_success_at"`
			LastError      string  `json:"last_error"`
			LastRun        any     `json:"last_run"`
		} `json:"status"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", res.Body.String(), err)
	}
	if got.Settings.Enabled || got.Settings.ReceiverBaseURL != "" || got.Settings.ServiceKeyConfigured ||
		got.Settings.ServiceKeyUnreadable || got.Settings.Source != "" || got.Settings.IntervalMinutes != 5 {
		t.Fatalf("settings = %+v, want disabled defaults", got.Settings)
	}
	if got.Status.Running || got.Status.LastFinishedAt != nil || got.Status.LastSuccessAt != nil ||
		got.Status.LastError != "" || got.Status.LastRun != nil {
		t.Fatalf("status = %+v, want no status", got.Status)
	}

	res = call("POST", "/usage-service/usage-export/run", "")
	if res.Code != http.StatusConflict || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("run: %d %s", res.Code, res.Body.String())
	}

	for _, tc := range []struct{ method, path string }{
		{"DELETE", "/usage-service/usage-export"},
		{"POST", "/usage-service/usage-export"},
		{"GET", "/usage-service/usage-export/run"},
		{"GET", "/usage-service/usage-export/other"},
	} {
		if res := call(tc.method, tc.path, ""); res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}
}
