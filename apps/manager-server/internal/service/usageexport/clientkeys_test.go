package usageexport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

type fakeSetupResolver struct {
	setup appmodel.Setup
	ok    bool
	err   error
}

func (r fakeSetupResolver) ResolveSetup(context.Context) (appmodel.Setup, bool, error) {
	return r.setup, r.ok, r.err
}

// fakeCPA serves GET /v0/management/api-keys with a fixed answer and counts
// the requests it received.
func fakeCPA(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v0/management/api-keys" {
			t.Errorf("unexpected CPA request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer mgmt-key" {
			t.Errorf("unexpected CPA auth header: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func TestClientKeysFromSetupSuccess(t *testing.T) {
	server, calls := fakeCPA(t, http.StatusOK, `{"api-keys":[" key-b ","key-a","key-b"]}`)
	read := ClientKeysFromSetup(fakeSetupResolver{
		setup: appmodel.Setup{CPAUpstreamURL: server.URL, ManagementKey: " mgmt-key "},
		ok:    true,
	})
	keys, err := read(context.Background())
	if err != nil {
		t.Fatalf("read client keys: %v", err)
	}
	if want := []string{"key-b", "key-a"}; !slices.Equal(keys.ClientKeys, want) {
		t.Fatalf("keys = %v, want %v", keys.ClientKeys, want)
	}
	if keys.ManagementKey != "mgmt-key" {
		t.Fatalf("management key = %q, want the trimmed key it read with", keys.ManagementKey)
	}
	if calls.Load() != 1 {
		t.Fatalf("CPA requests = %d, want 1", calls.Load())
	}
}

func TestClientKeysFromSetupExplicitEmptyList(t *testing.T) {
	server, _ := fakeCPA(t, http.StatusOK, `{"api-keys":[]}`)
	read := ClientKeysFromSetup(fakeSetupResolver{
		setup: appmodel.Setup{CPAUpstreamURL: server.URL, ManagementKey: "mgmt-key"},
		ok:    true,
	})
	keys, err := read(context.Background())
	if err != nil {
		t.Fatalf("read client keys: %v", err)
	}
	if keys.ClientKeys == nil || len(keys.ClientKeys) != 0 {
		t.Fatalf("keys = %#v, want an empty non-nil slice", keys.ClientKeys)
	}
}

func TestClientKeysFromSetupErrors(t *testing.T) {
	resolverErr := errors.New("settings store is down")
	cases := []struct {
		name     string
		resolver func(serverURL string) setupResolver
		status   int
		body     string
		wantCPA  bool
		wantIs   error
	}{
		{
			name:     "resolver error",
			resolver: func(string) setupResolver { return fakeSetupResolver{err: resolverErr} },
			wantIs:   resolverErr,
		},
		{
			name: "setup not configured",
			resolver: func(url string) setupResolver {
				return fakeSetupResolver{setup: appmodel.Setup{CPAUpstreamURL: url, ManagementKey: "mgmt-key"}}
			},
		},
		{
			name: "empty URL",
			resolver: func(string) setupResolver {
				return fakeSetupResolver{setup: appmodel.Setup{CPAUpstreamURL: "  ", ManagementKey: "mgmt-key"}, ok: true}
			},
		},
		{
			name: "empty management key",
			resolver: func(url string) setupResolver {
				return fakeSetupResolver{setup: appmodel.Setup{CPAUpstreamURL: url, ManagementKey: " "}, ok: true}
			},
		},
		{
			name: "CPA 500",
			resolver: func(url string) setupResolver {
				return fakeSetupResolver{setup: appmodel.Setup{CPAUpstreamURL: url, ManagementKey: "mgmt-key"}, ok: true}
			},
			status:  http.StatusInternalServerError,
			body:    `{"api-keys":["key-a"]}`,
			wantCPA: true,
		},
		{
			name: "malformed JSON",
			resolver: func(url string) setupResolver {
				return fakeSetupResolver{setup: appmodel.Setup{CPAUpstreamURL: url, ManagementKey: "mgmt-key"}, ok: true}
			},
			status:  http.StatusOK,
			body:    `{"api-keys":["key-a"`,
			wantCPA: true,
		},
		{
			name: "null api-keys",
			resolver: func(url string) setupResolver {
				return fakeSetupResolver{setup: appmodel.Setup{CPAUpstreamURL: url, ManagementKey: "mgmt-key"}, ok: true}
			},
			status:  http.StatusOK,
			body:    `{"api-keys":null}`,
			wantCPA: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			body := tc.body
			if body == "" {
				body = `{"api-keys":["key-a"]}`
			}
			server, calls := fakeCPA(t, status, body)
			keys, err := ClientKeysFromSetup(tc.resolver(server.URL))(context.Background())
			if err == nil {
				t.Fatalf("keys = %v, want an error", keys)
			}
			if keys.ClientKeys != nil || keys.ManagementKey != "" {
				t.Fatalf("keys = %+v, want none on error", keys)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("err = %v, want it to wrap %v", err, tc.wantIs)
			}
			if got := calls.Load() > 0; got != tc.wantCPA {
				t.Fatalf("CPA called = %v, want %v", got, tc.wantCPA)
			}
		})
	}
}
