package usageexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testAliasHashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testAliasHashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testAliasHashC = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	testAliasAt    = "2026-11-29T12:00:00.000Z"
	aliasOKAnswer  = `{"stored":2,"removed":1,"rejected":0,"stale":false}`
)

// aliasCapture records every request an alias test server received.
type aliasCapture struct {
	hits   atomic.Int32
	method string
	path   string
	auth   string
	ctype  string
	body   []byte
}

// newAliasServer answers every request with status and body and records the
// last request.
func newAliasServer(t *testing.T, status int, answer string) (*httptest.Server, *aliasCapture) {
	t.Helper()
	capture := &aliasCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture.hits.Add(1)
		capture.method = r.Method
		capture.path = r.URL.Path
		capture.auth = r.Header.Get("Authorization")
		capture.ctype = r.Header.Get("Content-Type")
		capture.body, _ = io.ReadAll(r.Body)
		writeJSON(w, status, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, capture
}

func TestPutAliasesSendsTheSnapshot(t *testing.T) {
	srv, capture := newAliasServer(t, http.StatusOK, `{"stored":2,"removed":1,"rejected":3,"stale":true}`)
	c, _ := newTestClient(t, srv, testServiceKey)

	result, code, err := c.putAliases(context.Background(), aliasRequest{
		GeneratedAt: testAliasAt,
		Aliases: []aliasEntry{
			{KeyHash: testAliasHashA, Alias: "Team A", UpdatedAtMs: 1700000000000},
			{KeyHash: testAliasHashB, Alias: "Bot <b>", UpdatedAtMs: 1700000000001},
		},
		OtherKeyHashes: []string{testAliasHashC},
	})
	if err != nil || code != "" {
		t.Fatalf("code = %q, err = %v", code, err)
	}
	if want := (aliasResult{Stored: 2, Removed: 1, Rejected: 3, Stale: true}); result != want {
		t.Fatalf("result = %+v, want %+v", result, want)
	}
	if capture.method != http.MethodPut || capture.path != aliasPath {
		t.Fatalf("request = %s %s", capture.method, capture.path)
	}
	if capture.auth != "Bearer "+testServiceKey || capture.ctype != "application/json" {
		t.Fatalf("auth = %q, content type = %q", capture.auth, capture.ctype)
	}
	want := `{"source":"cpa-main","generatedAt":"2026-11-29T12:00:00.000Z","aliases":[` +
		`{"keyHash":"` + testAliasHashA + `","alias":"Team A","updatedAtMs":1700000000000},` +
		`{"keyHash":"` + testAliasHashB + `","alias":"Bot \u003cb\u003e","updatedAtMs":1700000000001}],` +
		`"otherKeyHashes":["` + testAliasHashC + `"]}`
	if string(capture.body) != want {
		t.Fatalf("body = %s\nwant   %s", capture.body, want)
	}
}

func TestPutAliasesEmptySnapshot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		aliases []aliasEntry
		other   []string
	}{
		{"nil lists", nil, nil},
		{"empty lists", []aliasEntry{}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, capture := newAliasServer(t, http.StatusOK, `{"stored":0,"removed":4,"rejected":0,"stale":false}`)
			c, _ := newTestClient(t, srv, testServiceKey)

			result, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt, Aliases: tc.aliases, OtherKeyHashes: tc.other})
			if err != nil || code != "" || result.Removed != 4 {
				t.Fatalf("result = %+v, code = %q, err = %v", result, code, err)
			}
			want := `{"source":"cpa-main","generatedAt":"2026-11-29T12:00:00.000Z","aliases":[]}`
			if string(capture.body) != want {
				t.Fatalf("body = %s, want %s", capture.body, want)
			}
		})
	}
}

func TestPutAliasesFailureStatuses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		answer    string
		wantCode  aliasSyncCode
		wantHits  int32
		wantSleep int
	}{
		{"older receiver", http.StatusNotFound, `{"error":"not found"}`, aliasCodeNotSupported, 1, 0},
		{"not migrated", http.StatusServiceUnavailable, `{"retryable":false}`, aliasCodeUnavailable, 1, 0},
		{"retryable 503 exhausted", http.StatusServiceUnavailable, `{"retryable":true}`, aliasCodeUnavailable, maxRetries + 1, maxRetries},
		{"server error", http.StatusInternalServerError, `{"error":"boom"}`, "http_500", 1, 0},
		{"unauthorized", http.StatusUnauthorized, `{"error":"bad key"}`, "http_401", 1, 0},
		{"bad request", http.StatusBadRequest, `not json`, "http_400", 1, 0},
		{"too large", http.StatusRequestEntityTooLarge, ``, "http_413", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, capture := newAliasServer(t, tc.status, tc.answer)
			c, rec := newTestClient(t, srv, testServiceKey)

			result, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
			if err != nil || code != tc.wantCode || result != (aliasResult{}) {
				t.Fatalf("result = %+v, code = %q, err = %v; want code %q", result, code, err, tc.wantCode)
			}
			if capture.hits.Load() != tc.wantHits || len(rec.got()) != tc.wantSleep {
				t.Fatalf("hits = %d, sleeps = %v", capture.hits.Load(), rec.got())
			}
		})
	}
}

func TestPutAliasesRetriesA429ThenSucceeds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "3")
			writeJSON(w, http.StatusTooManyRequests, `{}`)
			return
		}
		writeJSON(w, http.StatusOK, aliasOKAnswer)
	}))
	defer srv.Close()
	c, rec := newTestClient(t, srv, testServiceKey)

	result, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
	if err != nil || code != "" || result.Stored != 2 {
		t.Fatalf("result = %+v, code = %q, err = %v", result, code, err)
	}
	if got := rec.got(); hits.Load() != 2 || len(got) != 1 || got[0] != 3*time.Second {
		t.Fatalf("hits = %d, sleeps = %v", hits.Load(), got)
	}
}

func TestPutAliasesRejectsAMalformedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		answer string
	}{
		{"not an object", http.StatusOK, `[1,2]`},
		{"null", http.StatusOK, `null`},
		{"not json", http.StatusOK, `ok`},
		{"empty", http.StatusOK, ``},
		{"missing stored", http.StatusOK, `{"removed":0,"rejected":0,"stale":false}`},
		{"missing removed", http.StatusOK, `{"stored":0,"rejected":0,"stale":false}`},
		{"missing rejected", http.StatusOK, `{"stored":0,"removed":0,"stale":false}`},
		{"missing stale", http.StatusOK, `{"stored":0,"removed":0,"rejected":0}`},
		{"null count", http.StatusOK, `{"stored":null,"removed":0,"rejected":0,"stale":false}`},
		{"string count", http.StatusOK, `{"stored":"2","removed":0,"rejected":0,"stale":false}`},
		{"fractional count", http.StatusOK, `{"stored":1.5,"removed":0,"rejected":0,"stale":false}`},
		{"negative stored", http.StatusOK, `{"stored":-1,"removed":0,"rejected":0,"stale":false}`},
		{"negative removed", http.StatusOK, `{"stored":0,"removed":-1,"rejected":0,"stale":false}`},
		{"negative rejected", http.StatusOK, `{"stored":0,"removed":0,"rejected":-1,"stale":false}`},
		{"string stale", http.StatusOK, `{"stored":0,"removed":0,"rejected":0,"stale":"false"}`},
		{"null stale", http.StatusOK, `{"stored":0,"removed":0,"rejected":0,"stale":null}`},
		{"oversized body", http.StatusOK, `{"pad":"` + strings.Repeat("x", maxResponseBytes) + `"}`},
		{"no content", http.StatusNoContent, ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, capture := newAliasServer(t, tc.status, tc.answer)
			c, rec := newTestClient(t, srv, testServiceKey)

			result, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
			if err != nil || code != aliasCodeInvalidResponse || result != (aliasResult{}) {
				t.Fatalf("result = %+v, code = %q, err = %v", result, code, err)
			}
			if capture.hits.Load() != 1 || len(rec.got()) != 0 {
				t.Fatalf("hits = %d, sleeps = %v", capture.hits.Load(), rec.got())
			}
		})
	}
}

func TestPutAliasesUnreadableAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Announce more than is sent, so reading the body fails.
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"stored":`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv, testServiceKey)

	_, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
	if err != nil || code != aliasCodeInvalidResponse {
		t.Fatalf("code = %q, err = %v", code, err)
	}
}

// aliasEntries builds n distinct valid entries.
func aliasEntries(n int) []aliasEntry {
	entries := make([]aliasEntry, n)
	for i := range entries {
		entries[i] = aliasEntry{KeyHash: fmt.Sprintf("%064x", i+1), Alias: fmt.Sprintf("key %d", i), UpdatedAtMs: 1}
	}
	return entries
}

func TestPutAliasesEntryLimit(t *testing.T) {
	srv, capture := newAliasServer(t, http.StatusOK, aliasOKAnswer)
	c, _ := newTestClient(t, srv, testServiceKey)

	_, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt, Aliases: aliasEntries(maxAliasEntries)})
	if err != nil || code != "" || capture.hits.Load() != 1 {
		t.Fatalf("1000 entries: code = %q, err = %v, hits = %d", code, err, capture.hits.Load())
	}
	var sent aliasBody
	if err := json.Unmarshal(capture.body, &sent); err != nil || len(sent.Aliases) != maxAliasEntries {
		t.Fatalf("sent %d aliases, err = %v", len(sent.Aliases), err)
	}

	_, code, err = c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt, Aliases: aliasEntries(maxAliasEntries + 1)})
	if err != nil || code != aliasCodeTooManyAliases || capture.hits.Load() != 1 {
		t.Fatalf("1001 entries: code = %q, err = %v, hits = %d", code, err, capture.hits.Load())
	}
}

// requestOfSize builds a request whose encoded body is exactly size bytes.
func requestOfSize(t *testing.T, c *receiverClient, size int) aliasRequest {
	t.Helper()
	request := aliasRequest{GeneratedAt: testAliasAt, Aliases: []aliasEntry{{KeyHash: testAliasHashA, Alias: "", UpdatedAtMs: 1}}}
	base, err := json.Marshal(aliasBody{Source: c.source, GeneratedAt: request.GeneratedAt, Aliases: request.Aliases})
	if err != nil {
		t.Fatal(err)
	}
	request.Aliases[0].Alias = strings.Repeat("a", size-len(base))
	return request
}

func TestPutAliasesBodyLimit(t *testing.T) {
	var hits atomic.Int32
	var gotBytes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		data, _ := io.ReadAll(r.Body)
		gotBytes.Store(int64(len(data)))
		writeJSON(w, http.StatusOK, aliasOKAnswer)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv, testServiceKey)

	_, code, err := c.putAliases(context.Background(), requestOfSize(t, c, maxAliasBodyBytes))
	if err != nil || code != "" || hits.Load() != 1 || gotBytes.Load() != maxAliasBodyBytes {
		t.Fatalf("1 MiB body: code = %q, err = %v, hits = %d, bytes = %d", code, err, hits.Load(), gotBytes.Load())
	}

	_, code, err = c.putAliases(context.Background(), requestOfSize(t, c, maxAliasBodyBytes+1))
	if err != nil || code != aliasCodeBodyTooLarge || hits.Load() != 1 {
		t.Fatalf("1 MiB + 1 body: code = %q, err = %v, hits = %d", code, err, hits.Load())
	}
}

func TestPutAliasesTransportFailures(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			targetHits.Add(1)
			writeJSON(w, http.StatusOK, aliasOKAnswer)
		}))
		defer target.Close()
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+aliasPath, http.StatusTemporaryRedirect)
		}))
		defer origin.Close()
		c, rec := newTestClient(t, origin, testServiceKey)

		_, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
		if err != nil || code != aliasCodeRedirect || targetHits.Load() != 0 || len(rec.got()) != 0 {
			t.Fatalf("code = %q, err = %v, target hits = %d, sleeps = %v", code, err, targetHits.Load(), rec.got())
		}
	})

	t.Run("timeout", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			// The server notices a closed connection only once the body is read.
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}))
		defer srv.Close()
		c, rec := newTestClient(t, srv, testServiceKey)
		c.timeout = 50 * time.Millisecond

		_, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
		if err != nil || code != aliasCodeTimeout || hits.Load() != 1 || len(rec.got()) != 0 {
			t.Fatalf("code = %q, err = %v, hits = %d, sleeps = %v", code, err, hits.Load(), rec.got())
		}
	})

	t.Run("closed server", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		c, _ := newTestClient(t, srv, testServiceKey)
		srv.Close()

		_, code, err := c.putAliases(context.Background(), aliasRequest{GeneratedAt: testAliasAt})
		if err != nil || code != aliasCodeNetwork {
			t.Fatalf("code = %q, err = %v", code, err)
		}
	})
}

func TestPutAliasesCancellation(t *testing.T) {
	t.Run("before the request", func(t *testing.T) {
		srv, capture := newAliasServer(t, http.StatusOK, aliasOKAnswer)
		c, _ := newTestClient(t, srv, testServiceKey)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		result, code, err := c.putAliases(ctx, aliasRequest{GeneratedAt: testAliasAt})
		if !errors.Is(err, context.Canceled) || code != "" || result != (aliasResult{}) {
			t.Fatalf("result = %+v, code = %q, err = %v", result, code, err)
		}
		if capture.hits.Load() != 0 {
			t.Fatalf("hits = %d", capture.hits.Load())
		}
	})

	// A cancelled run is reported as cancelled, not as a local size-limit
	// outcome the caller would record over the previous alias_sync.
	t.Run("before a local limit check", func(t *testing.T) {
		srv, capture := newAliasServer(t, http.StatusOK, aliasOKAnswer)
		c, _ := newTestClient(t, srv, testServiceKey)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		for name, request := range map[string]aliasRequest{
			"too many aliases": {GeneratedAt: testAliasAt, Aliases: aliasEntries(maxAliasEntries + 1)},
			"body too large":   requestOfSize(t, c, maxAliasBodyBytes+1),
		} {
			_, code, err := c.putAliases(ctx, request)
			if !errors.Is(err, context.Canceled) || code != "" {
				t.Fatalf("%s: code = %q, err = %v, want the cancellation", name, code, err)
			}
		}
		if capture.hits.Load() != 0 {
			t.Fatalf("hits = %d", capture.hits.Load())
		}
	})

	t.Run("during the request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			cancel()
			<-r.Context().Done()
		}))
		defer srv.Close()
		c, _ := newTestClient(t, srv, testServiceKey)

		_, code, err := c.putAliases(ctx, aliasRequest{GeneratedAt: testAliasAt})
		if !errors.Is(err, context.Canceled) || code != "" {
			t.Fatalf("code = %q, err = %v", code, err)
		}
	})

	t.Run("while waiting to retry", func(t *testing.T) {
		srv, _ := newAliasServer(t, http.StatusServiceUnavailable, `{"retryable":true}`)
		c, _ := newTestClient(t, srv, testServiceKey)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.sleep = func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		}

		_, code, err := c.putAliases(ctx, aliasRequest{GeneratedAt: testAliasAt})
		if !errors.Is(err, context.Canceled) || code != "" {
			t.Fatalf("code = %q, err = %v", code, err)
		}
	})
}

// TestPutAliasesNeverReturnsReceiverText checks that a receiver error body
// echoing an alias and a hash reaches none of the returned values.
func TestPutAliasesNeverReturnsReceiverText(t *testing.T) {
	const secretAlias = "Finance team alias"
	echo := `{"error":"rejected ` + secretAlias + `","details":["` + testAliasHashA + `"]}`
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv, _ := newAliasServer(t, status, echo)
			c, _ := newTestClient(t, srv, testServiceKey)

			result, code, err := c.putAliases(context.Background(), aliasRequest{
				GeneratedAt: testAliasAt,
				Aliases:     []aliasEntry{{KeyHash: testAliasHashA, Alias: secretAlias, UpdatedAtMs: 1}},
			})
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			returned := fmt.Sprintf("%+v %s", result, code)
			for _, secret := range []string{secretAlias, "Finance", testAliasHashA, "rejected"} {
				if strings.Contains(returned, secret) {
					t.Fatalf("returned values %q carry %q", returned, secret)
				}
			}
		})
	}
}

func TestAliasFailureCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want aliasSyncCode
	}{
		{"redirect", &ReceiverError{cause: errRedirectRefused}, aliasCodeRedirect},
		{"timeout", &ReceiverError{cause: context.DeadlineExceeded}, aliasCodeTimeout},
		{"unreadable 2xx", &ReceiverError{Status: http.StatusOK}, aliasCodeInvalidResponse},
		{"404", &ReceiverError{Status: http.StatusNotFound}, aliasCodeNotSupported},
		{"503", &ReceiverError{Status: http.StatusServiceUnavailable}, aliasCodeUnavailable},
		{"429 exhausted", &ReceiverError{Status: http.StatusTooManyRequests}, "http_429"},
		{"403", &ReceiverError{Status: http.StatusForbidden}, "http_403"},
		{"network", &ReceiverError{}, aliasCodeNetwork},
		{"plain error", errors.New("dial failed"), aliasCodeNetwork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := aliasFailureCode(tc.err); got != tc.want {
				t.Fatalf("aliasFailureCode = %q, want %q", got, tc.want)
			}
		})
	}
}
