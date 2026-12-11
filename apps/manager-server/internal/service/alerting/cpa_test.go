package alerting

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	testManagementKey = "mgmt-key-synthetic-7f3a9c"
	testRawClientKey  = "client-key-synthetic-0001-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJ"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return body
}

func credentialsByIndex(t *testing.T, credentials []CredentialState) map[string]CredentialState {
	t.Helper()
	out := make(map[string]CredentialState, len(credentials))
	for _, credential := range credentials {
		out[credential.AuthIndex] = credential
	}
	return out
}

func newFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	credentials := readFixture(t, "credentials.json")
	routing := readFixture(t, "routing_profiles.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testManagementKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case credentialsPath:
			_, _ = w.Write(credentials)
		case routingProfilesPath:
			_, _ = w.Write(routing)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestFetchCredentialsParsesLiveShape(t *testing.T) {
	server := newFixtureServer(t)
	client := NewCPAClient(nil)

	credentials, err := client.FetchCredentials(context.Background(), server.URL+"/", testManagementKey)
	if err != nil {
		t.Fatalf("FetchCredentials: %v", err)
	}
	if len(credentials) != 8 {
		t.Fatalf("got %d credentials, want 8", len(credentials))
	}
	byIndex := credentialsByIndex(t, credentials)

	claudeA := byIndex["claude-a"]
	if claudeA.Provider != ProviderClaude || claudeA.AuthType != AuthTypeOAuth || !claudeA.IsSubscription() {
		t.Fatalf("claude-a identity = %+v", claudeA)
	}
	if claudeA.Label != "Claude A" || claudeA.Account != "a@example.test" || claudeA.Status != "active" {
		t.Fatalf("claude-a labels = %+v", claudeA)
	}
	if !claudeA.Weekly.Known || claudeA.Weekly.UsedPercent != 51 {
		t.Fatalf("claude-a weekly = %+v, want 51%%", claudeA.Weekly)
	}
	if !claudeA.Weekly.ResetAt.Equal(time.Unix(1797000000, 0)) {
		t.Fatalf("claude-a reset = %v", claudeA.Weekly.ResetAt)
	}
	if want := time.Date(2026, 12, 10, 11, 58, 0, 0, time.UTC); !claudeA.ObservedAt.Equal(want) {
		t.Fatalf("claude-a observed_at = %v, want %v", claudeA.ObservedAt, want)
	}
	if claudeA.PlanType != "" {
		t.Fatalf("claude plan type must stay empty, got %q", claudeA.PlanType)
	}

	claudeB := byIndex["claude-b"]
	if !claudeB.QuotaBlocked || !claudeB.Unavailable || claudeB.Status != "error" {
		t.Fatalf("claude-b blocking state = %+v", claudeB)
	}
	if want := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC); !claudeB.NextRetryAfter.Equal(want) {
		t.Fatalf("claude-b next_retry_after = %v, want %v", claudeB.NextRetryAfter, want)
	}
	if claudeB.Label != "b@example.test" {
		t.Fatalf("claude-b label falls back to the e-mail, got %q", claudeB.Label)
	}

	if claudeC := byIndex["claude-c"]; !claudeC.Disabled || claudeC.Weekly.Known || !claudeC.ObservedAt.IsZero() {
		t.Fatalf("claude-c without quota = %+v", claudeC)
	}

	apiKey := byIndex["claude-api"]
	if apiKey.AuthType != AuthTypeAPIKey || apiKey.IsSubscription() {
		t.Fatalf("claude-api auth type = %+v", apiKey)
	}
	assertNoSecrets(t, []string{fmt.Sprintf("%+v", credentials)}, "sk-test-raw-api-key-0000000000")
}

func TestFetchCredentialsHeaderCase(t *testing.T) {
	server := newFixtureServer(t)
	credentials, err := NewCPAClient(nil).FetchCredentials(context.Background(), server.URL, testManagementKey)
	if err != nil {
		t.Fatalf("FetchCredentials: %v", err)
	}
	byIndex := credentialsByIndex(t, credentials)
	// claude-a uses canonical header case, claude-b lower case.
	for _, index := range []string{"claude-a", "claude-b"} {
		if !byIndex[index].Weekly.Known {
			t.Fatalf("%s weekly window not parsed: %+v", index, byIndex[index].Weekly)
		}
	}
	if got := byIndex["claude-b"].Weekly.UsedPercent; got != 100 {
		t.Fatalf("claude-b used = %v, want 100", got)
	}
	// codex-a uses canonical case, codex-b lower case.
	if !byIndex["codex-a"].Weekly.Known || !byIndex["codex-b"].Weekly.Known {
		t.Fatalf("codex weekly windows not parsed: %+v / %+v", byIndex["codex-a"].Weekly, byIndex["codex-b"].Weekly)
	}
}

func TestFetchCredentialsMalformedValuesAreUnknown(t *testing.T) {
	server := newFixtureServer(t)
	credentials, err := NewCPAClient(nil).FetchCredentials(context.Background(), server.URL, testManagementKey)
	if err != nil {
		t.Fatalf("FetchCredentials: %v", err)
	}
	byIndex := credentialsByIndex(t, credentials)

	claudeD := byIndex["claude-d"]
	if claudeD.Weekly.Known || !claudeD.Weekly.ResetAt.IsZero() {
		t.Fatalf("garbage Claude signals must be unknown, got %+v", claudeD.Weekly)
	}
	if !claudeD.NextRetryAfter.IsZero() || !claudeD.ObservedAt.IsZero() {
		t.Fatalf("garbage times must be zero, got retry=%v observed=%v", claudeD.NextRetryAfter, claudeD.ObservedAt)
	}

	codexC := byIndex["codex-c"]
	if codexC.Weekly.Known {
		t.Fatalf("garbage Codex percents must be unknown, got %+v", codexC.Weekly)
	}
	if codexC.PlanType != "team" {
		t.Fatalf("codex-c plan type = %q, want team", codexC.PlanType)
	}
}

func TestCodexWeeklyWindowSelection(t *testing.T) {
	server := newFixtureServer(t)
	credentials, err := NewCPAClient(nil).FetchCredentials(context.Background(), server.URL, testManagementKey)
	if err != nil {
		t.Fatalf("FetchCredentials: %v", err)
	}
	byIndex := credentialsByIndex(t, credentials)

	// codex-a: the weekly window is the secondary one.
	codexA := byIndex["codex-a"]
	if codexA.Weekly.UsedPercent != 42.5 || !codexA.Weekly.ResetAt.Equal(time.Unix(1797200000, 0)) {
		t.Fatalf("codex-a weekly = %+v, want secondary 42.5%% reset 1797200000", codexA.Weekly)
	}
	if codexA.PlanType != "prolite" {
		t.Fatalf("codex-a plan = %q, want prolite", codexA.PlanType)
	}

	// codex-b: the weekly window is the primary one.
	codexB := byIndex["codex-b"]
	if codexB.Weekly.UsedPercent != 77 || !codexB.Weekly.ResetAt.Equal(time.Unix(1797300000, 0)) {
		t.Fatalf("codex-b weekly = %+v, want primary 77%% reset 1797300000", codexB.Weekly)
	}
	if codexB.PlanType != "pro" {
		t.Fatalf("codex-b plan = %q, want pro", codexB.PlanType)
	}
}

func TestParseCodexWeeklyEdgeCases(t *testing.T) {
	observed := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		signals map[string]string
		known   bool
		used    float64
		resetAt time.Time
	}{
		{name: "no signals"},
		{
			name:    "missing window minutes",
			signals: map[string]string{"x-codex-primary-used-percent": "10"},
		},
		{
			name: "only primary weekly",
			signals: map[string]string{
				"x-codex-primary-used-percent":        "30",
				"x-codex-primary-window-minutes":      "10080",
				"x-codex-primary-reset-after-seconds": "7200",
			},
			known:   true,
			used:    30,
			resetAt: observed.Add(2 * time.Hour),
		},
		{
			name: "infinite window minutes ignored",
			signals: map[string]string{
				"x-codex-primary-used-percent":     "30",
				"x-codex-primary-window-minutes":   "+Inf",
				"x-codex-secondary-used-percent":   "60",
				"x-codex-secondary-window-minutes": "10080",
			},
			known: true,
			used:  60,
		},
		{
			// The weekly headers are invalid: the 5-hour window must not
			// stand in for them.
			name: "five-hour window alone is not weekly",
			signals: map[string]string{
				"x-codex-primary-used-percent":        "95",
				"x-codex-primary-window-minutes":      "300",
				"x-codex-primary-reset-after-seconds": "600",
				"x-codex-secondary-used-percent":      "oops",
				"x-codex-secondary-window-minutes":    "10080",
			},
		},
		{
			name: "monthly window kept",
			signals: map[string]string{
				"x-codex-primary-used-percent":     "20",
				"x-codex-primary-window-minutes":   "300",
				"x-codex-secondary-used-percent":   "40",
				"x-codex-secondary-window-minutes": "43200",
			},
			known: true,
			used:  40,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			window, _ := parseCodexWeekly(tc.signals, observed)
			if window.Known != tc.known || window.UsedPercent != tc.used || !window.ResetAt.Equal(tc.resetAt) {
				t.Fatalf("window = %+v, want known=%v used=%v reset=%v", window, tc.known, tc.used, tc.resetAt)
			}
		})
	}
}

func TestParseClaudeWeeklyEdgeCases(t *testing.T) {
	cases := []struct {
		name    string
		signals map[string]string
		known   bool
		used    float64
	}{
		{name: "missing"},
		{name: "negative", signals: map[string]string{claudeWeeklyUtilizationSignal: "-0.1"}},
		{name: "nan", signals: map[string]string{claudeWeeklyUtilizationSignal: "NaN"}},
		{name: "no reset", signals: map[string]string{claudeWeeklyUtilizationSignal: " 0.25 "}, known: true, used: 25},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			window := parseClaudeWeekly(tc.signals)
			if window.Known != tc.known || window.UsedPercent != tc.used || !window.ResetAt.IsZero() {
				t.Fatalf("window = %+v, want known=%v used=%v", window, tc.known, tc.used)
			}
		})
	}
}

func TestFetchRoutingParsesProfiles(t *testing.T) {
	server := newFixtureServer(t)
	routing, err := NewCPAClient(nil).FetchRouting(context.Background(), server.URL, testManagementKey)
	if err != nil {
		t.Fatalf("FetchRouting: %v", err)
	}

	sharedClaude := routing.Shared.Providers[ProviderClaude]
	if sharedClaude.Mode != "subscription" || sharedClaude.APICredential != "claude-api" || sharedClaude.FallbackTarget != "api" {
		t.Fatalf("shared claude routing = %+v", sharedClaude)
	}
	if routing.Shared.Providers[ProviderCodex].APICredential != "codex-api" {
		t.Fatalf("shared codex routing = %+v", routing.Shared.Providers[ProviderCodex])
	}

	if len(routing.KeyProfiles) != 1 {
		t.Fatalf("got %d key profiles, want 1 (the empty key is dropped)", len(routing.KeyProfiles))
	}
	keyProfile := routing.KeyProfiles[0]
	if want := usage.HashAPIKey(testRawClientKey); keyProfile.KeyHash != want {
		t.Fatalf("key hash = %q, want %q", keyProfile.KeyHash, want)
	}
	keyCodex := keyProfile.Profile.Providers[ProviderCodex]
	if !keyCodex.Disabled || keyCodex.Mode != "subscription" || keyCodex.FallbackTarget != "codex" {
		t.Fatalf("key codex routing must be normalised, got %+v", keyCodex)
	}
	if keyProfile.Profile.Providers[ProviderClaude].Mode != "api" {
		t.Fatalf("key claude routing = %+v", keyProfile.Profile.Providers[ProviderClaude])
	}

	if got := routing.APICredentials[ProviderClaude]; len(got) != 1 || got[0].AuthIndex != "claude-api" || got[0].Label != "Claude API" {
		t.Fatalf("claude api credentials = %+v", got)
	}
	if got := routing.APICredentials[ProviderCodex]; len(got) != 1 || !got[0].Disabled {
		t.Fatalf("codex api credentials = %+v", got)
	}

	assertNoSecrets(t, []string{fmt.Sprintf("%+v", routing), fmt.Sprintf("%#v", routing)}, testRawClientKey)
}

func TestParseRoutingSupportedFlag(t *testing.T) {
	for _, tc := range []struct {
		body        string
		unsupported bool
	}{
		{`{"shared":{"providers":{}}}`, false},
		{`{"supported":true,"shared":{"providers":{}}}`, false},
		{`{"supported":false,"shared":{"providers":{}}}`, true},
	} {
		routing, err := parseRouting([]byte(tc.body))
		if err != nil || routing.Unsupported != tc.unsupported {
			t.Fatalf("parseRouting(%s) = unsupported %v, %v; want %v", tc.body, routing.Unsupported, err, tc.unsupported)
		}
	}
}

func TestParseRoutingRequiresSharedProviders(t *testing.T) {
	// A 200 without the shared providers must fail the routing poll, so the
	// last good profiles stay in use instead of empty ones.
	for _, body := range []string{`null`, `{}`, `{"shared":null}`, `{"shared":{}}`, `{"shared":{"providers":null}}`, `{"keys":[]}`} {
		if _, err := parseRouting([]byte(body)); err == nil {
			t.Errorf("parseRouting(%s) succeeded; an answer without the shared providers must fail", body)
		}
	}
}

func TestParseCredentialsRequiresFilesList(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"files":null}`, `{"error":"not here"}`} {
		if _, err := parseCredentials([]byte(body)); err == nil {
			t.Errorf("parseCredentials(%s) succeeded; an answer without the files list must fail", body)
		}
	}
	// A malformed entry fails the poll too: skipped, it would read as a
	// credential that is gone and resolve its alerts.
	for _, body := range []string{`{"files":[null]}`, `{"files":[1]}`, `{"files":["x"]}`, `{"files":[{"auth_index":"0"},null]}`} {
		if _, err := parseCredentials([]byte(body)); err == nil {
			t.Errorf("parseCredentials(%s) succeeded; a malformed files entry must fail", body)
		}
	}
	// So does CPA's disk listing, sent while its auth manager is unavailable:
	// its entries have no auth_index, so it says nothing about the pool.
	disk := `{"observed_at":"2026-12-11T10:00:00Z","files":[{"name":"claude-a.json","size":512,` +
		`"modtime":"2026-12-10T08:00:00Z","cooldowns":null,"type":"claude","email":"a@example.com","quota_reserve_active":false}]}`
	for _, body := range []string{disk, `{"files":[{"auth_index":"0"},{"name":"b.json"}]}`, `{"files":[{"auth_index":null}]}`} {
		if _, err := parseCredentials([]byte(body)); err == nil {
			t.Errorf("parseCredentials(%s) succeeded; an entry without auth_index must fail", body)
		}
	}
	credentials, err := parseCredentials([]byte(`{"files":[]}`))
	if err != nil || len(credentials) != 0 {
		t.Fatalf("an empty pool = %+v, %v", credentials, err)
	}
}

func TestRoutingProfileForKeyHash(t *testing.T) {
	server := newFixtureServer(t)
	routing, err := NewCPAClient(nil).FetchRouting(context.Background(), server.URL, testManagementKey)
	if err != nil {
		t.Fatalf("FetchRouting: %v", err)
	}
	hash := usage.HashAPIKey(testRawClientKey)

	for _, candidate := range []string{hash, strings.ToUpper(hash), " " + hash + " "} {
		if got := routing.ProfileForKeyHash(candidate).Providers[ProviderClaude].Mode; got != "api" {
			t.Fatalf("ProfileForKeyHash(%q) claude mode = %q, want the key profile", candidate, got)
		}
	}
	for _, candidate := range []string{"", "deadbeef"} {
		if got := routing.ProfileForKeyHash(candidate).Providers[ProviderClaude].Mode; got != "subscription" {
			t.Fatalf("ProfileForKeyHash(%q) claude mode = %q, want the shared profile", candidate, got)
		}
	}
}

// A client key that is itself 64 hex characters (openssl rand -hex 32) must
// still be hashed, because the collector hashes every key it sees.
func TestRoutingHexClientKeyMatchesCollectorHash(t *testing.T) {
	const hexKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	routingBody := fmt.Sprintf(`{"shared":{"providers":{"claude":{"mode":"subscription","api-credential":"claude-api","fallback":{"target":"api"}}}},
		"keys":[{"key":%q,"profile":{"providers":{"claude":{"mode":"api","api-credential":"claude-api"}}}}]}`, hexKey)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(routingBody))
	}))
	t.Cleanup(server.Close)

	routing, err := NewCPAClient(nil).FetchRouting(context.Background(), server.URL, testManagementKey)
	if err != nil {
		t.Fatalf("FetchRouting: %v", err)
	}
	event, err := usage.NormalizeRaw([]byte(fmt.Sprintf(`{"provider":"claude","api_key":%q}`, hexKey)))
	if err != nil {
		t.Fatalf("NormalizeRaw: %v", err)
	}
	if event.APIKeyHash == "" {
		t.Fatal("collector event has no APIKeyHash")
	}
	if got := routing.ProfileForKeyHash(event.APIKeyHash).Providers[ProviderClaude].Mode; got != "api" {
		t.Fatalf("collector-hashed event resolved to mode %q, want the key profile", got)
	}
	assertNoSecrets(t, []string{fmt.Sprintf("%+v", routing), fmt.Sprintf("%#v", routing)}, hexKey)
}

func TestFetchErrors(t *testing.T) {
	hostileBody := fmt.Sprintf(`{"error":"bad key %s","keys":[{"key":"%s"}]}`, testManagementKey, testRawClientKey)
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		maxBytes   int64
		wantReason string
		wantStatus int
	}{
		{
			name: "non-2xx echoing secrets",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(hostileBody))
			},
			wantReason: CPAErrorStatus,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "server error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(hostileBody))
			},
			wantReason: CPAErrorStatus,
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "invalid JSON echoing secrets",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("<html>" + testManagementKey + " " + testRawClientKey + "</html>"))
			},
			wantReason: CPAErrorInvalidJSON,
		},
		{
			name: "wrong JSON type echoing secrets",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"files":%q,"shared":%q,"keys":%q}`, testRawClientKey, testManagementKey, testRawClientKey)
			},
			wantReason: CPAErrorInvalidJSON,
		},
		{
			name: "oversized body",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"files":[],"pad":"` + strings.Repeat("x", 256) + testRawClientKey + `"}`))
			},
			maxBytes:   128,
			wantReason: CPAErrorTooLarge,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			client := NewCPAClient(nil)
			if tc.maxBytes > 0 {
				client.maxResponseBytes = tc.maxBytes
			}

			_, credErr := client.FetchCredentials(context.Background(), server.URL, testManagementKey)
			_, routeErr := client.FetchRouting(context.Background(), server.URL, testManagementKey)
			for path, err := range map[string]error{credentialsPath: credErr, routingProfilesPath: routeErr} {
				var cpaErr *CPAError
				if !errors.As(err, &cpaErr) {
					t.Fatalf("%s: error %v is not a *CPAError", path, err)
				}
				if cpaErr.Path != path || cpaErr.Method != http.MethodGet || cpaErr.Reason != tc.wantReason || cpaErr.StatusCode != tc.wantStatus {
					t.Fatalf("%s: error = %+v, want reason %q status %d", path, cpaErr, tc.wantReason, tc.wantStatus)
				}
				log.Printf("[alerts] poll failed: %v", err)
				assertNoSecrets(t, []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)},
					testManagementKey, testRawClientKey, "bad key")
			}
			if !strings.Contains(logs.String(), credentialsPath) {
				t.Fatalf("log capture did not record the error line: %q", logs.String())
			}
		})
	}
}

func TestFetchTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := NewCPAClient(nil).FetchCredentials(ctx, server.URL, testManagementKey)
	var cpaErr *CPAError
	if !errors.As(err, &cpaErr) || cpaErr.Reason != CPAErrorTimeout {
		t.Fatalf("error = %v, want a timeout CPAError", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error must unwrap to context.DeadlineExceeded, got %v", err)
	}
	assertNoSecrets(t, []string{err.Error()}, testManagementKey, server.URL)
}

func TestFetchClientTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	client := NewCPAClient(&http.Client{Timeout: 20 * time.Millisecond})
	_, err := client.FetchRouting(context.Background(), server.URL, testManagementKey)
	var cpaErr *CPAError
	if !errors.As(err, &cpaErr) || cpaErr.Reason != CPAErrorTimeout || cpaErr.Path != routingProfilesPath {
		t.Fatalf("error = %v, want a timeout CPAError on %s", err, routingProfilesPath)
	}
}

func TestFetchConnectionRefused(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()

	_, err := NewCPAClient(nil).FetchCredentials(context.Background(), url, testManagementKey)
	var cpaErr *CPAError
	if !errors.As(err, &cpaErr) || cpaErr.Reason != CPAErrorRequest {
		t.Fatalf("error = %v, want a request CPAError", err)
	}
	assertNoSecrets(t, []string{err.Error()}, url, testManagementKey)
}

func TestNewCPAClientDefaultTimeout(t *testing.T) {
	client := NewCPAClient(nil)
	if client.httpClient.Timeout != DefaultCPATimeout {
		t.Fatalf("default timeout = %v, want %v", client.httpClient.Timeout, DefaultCPATimeout)
	}
	if client.httpClient == http.DefaultClient {
		t.Fatal("the CPA client must not share http.DefaultClient")
	}
}

func TestParseCredentialsReadsSignInAndStatusMessage(t *testing.T) {
	credentials, err := parseCredentials([]byte(`{"files":[
		{"auth_index":"c1","provider":"claude","account_type":"oauth","status":"error","unavailable":true,
		 "requires_sign_in":true,"status_message":" unauthorized (refresh token invalid) "},
		{"auth_index":"c2","provider":"codex","account_type":"oauth","status":"active"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c := credentials[0]; !c.RequiresSignIn || c.StatusMessage != "unauthorized (refresh token invalid)" {
		t.Fatalf("c1 = %+v", c)
	}
	if c := credentials[1]; c.RequiresSignIn || c.StatusMessage != "" {
		t.Fatalf("c2 = %+v", c)
	}
}

func TestCredentialAuthFailure(t *testing.T) {
	sub := func(c CredentialState) CredentialState {
		c.Provider, c.AuthIndex, c.AuthType = ProviderClaude, "a1", AuthTypeOAuth
		return c
	}
	cases := []struct {
		name       string
		credential CredentialState
		wantStatus string
		want       bool
	}{
		{name: "refresh token invalid", credential: sub(CredentialState{Status: "error", Unavailable: true, RequiresSignIn: true,
			StatusMessage: "unauthorized (refresh token invalid)"}), wantStatus: "unauthorized (refresh token invalid)", want: true},
		{name: "sign-in required without a message", credential: sub(CredentialState{Status: "error", Unavailable: true, RequiresSignIn: true}),
			wantStatus: "sign-in required", want: true},
		{name: "sign-in required while the access token still works", credential: sub(CredentialState{Status: "active", RequiresSignIn: true})},
		{name: "401 cooldown", credential: sub(CredentialState{Status: "error", Unavailable: true, StatusMessage: "unauthorized"}),
			wantStatus: "unauthorized", want: true},
		{name: "402/403 cooldown", credential: sub(CredentialState{Status: "error", Unavailable: true, StatusMessage: "payment_required"}),
			wantStatus: "payment_required", want: true},
		{name: "invalid grant", credential: sub(CredentialState{Status: "error", Unavailable: true, StatusMessage: "invalid_grant"}),
			wantStatus: "invalid_grant", want: true},
		{name: "ToS suspension disabled by CPA", credential: sub(CredentialState{Status: "disabled", Disabled: true, Unavailable: true,
			StatusMessage: "tos_violation"}), wantStatus: "tos_violation", want: true},
		{name: "disabled by hand", credential: sub(CredentialState{Status: "disabled", Disabled: true, StatusMessage: "disabled via management API"})},
		{name: "disabled by hand after a failed refresh", credential: sub(CredentialState{Status: "disabled", Disabled: true, Unavailable: true,
			RequiresSignIn: true, StatusMessage: "disabled (invalid grant)"})},
		{name: "quota block", credential: sub(CredentialState{Status: "error", Unavailable: true, QuotaBlocked: true, StatusMessage: "quota exhausted"})},
		{name: "transient upstream error", credential: sub(CredentialState{Status: "error", Unavailable: true, StatusMessage: "transient upstream error"})},
		{name: "active", credential: sub(CredentialState{Status: "active"})},
		{name: "api key", credential: CredentialState{Provider: ProviderClaude, AuthIndex: "k1", AuthType: AuthTypeAPIKey, Status: "error",
			Unavailable: true, StatusMessage: "unauthorized"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, ok := tc.credential.AuthFailure()
			if ok != tc.want || (ok && status != tc.wantStatus) {
				t.Fatalf("AuthFailure() = %q, %v; want %q, %v", status, ok, tc.wantStatus, tc.want)
			}
		})
	}
}
