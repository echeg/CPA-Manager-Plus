package usageexport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testServiceKey = "svc_test_key_0123456789abcdef"

var clientNow = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// recordedSleep collects the waits a client asked for and never waits.
type recordedSleep struct {
	mu     sync.Mutex
	delays []time.Duration
}

func (r *recordedSleep) sleep(ctx context.Context, d time.Duration) error {
	r.mu.Lock()
	r.delays = append(r.delays, d)
	r.mu.Unlock()
	return ctx.Err()
}

func (r *recordedSleep) got() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.delays...)
}

// newTestClient builds a client for srv with a fake clock and a recording
// sleep. srv's own client is used so loopback HTTP is accepted.
func newTestClient(t *testing.T, srv *httptest.Server, key string) (*receiverClient, *recordedSleep) {
	t.Helper()
	c, err := newReceiverClient(srv.URL+"/", key, "cpa-main", srv.Client())
	if err != nil {
		t.Fatalf("newReceiverClient: %v", err)
	}
	rec := &recordedSleep{}
	c.sleep = rec.sleep
	c.now = func() time.Time { return clientNow }
	return c, rec
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestFetchState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		latest *string
	}{
		{name: "with cursor", body: `{"source":"cpa-main","latestBucket":"2026-11-29T10:00:00Z","lastUploadAt":"2026-11-29T10:05:00.000Z"}`, latest: ptr("2026-11-29T10:00:00Z")},
		{name: "without cursor", body: `{"source":"cpa-main","latestBucket":null,"lastUploadAt":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotReq *http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotReq = r.Clone(context.Background())
				writeJSON(w, http.StatusOK, tc.body)
			}))
			defer srv.Close()
			c, _ := newTestClient(t, srv, testServiceKey)

			state, err := c.fetchState(context.Background())
			if err != nil {
				t.Fatalf("fetchState: %v", err)
			}
			if gotReq.Method != http.MethodGet || gotReq.URL.Path != receiverPath || gotReq.URL.RawQuery != "source=cpa-main" {
				t.Fatalf("request = %s %s?%s", gotReq.Method, gotReq.URL.Path, gotReq.URL.RawQuery)
			}
			if got := gotReq.Header.Get("Authorization"); got != "Bearer "+testServiceKey {
				t.Fatalf("Authorization = %q", got)
			}
			if (state.LatestBucket == nil) != (tc.latest == nil) || (tc.latest != nil && *state.LatestBucket != *tc.latest) {
				t.Fatalf("LatestBucket = %v, want %v", state.LatestBucket, tc.latest)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// TestFetchStateRejectsAnUnexpectedAnswer covers 200 answers that are not the
// contract's state: they fail instead of reading as "no cursor yet", which
// would restart from the lookback.
func TestFetchStateRejectsAnUnexpectedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantErr string
	}{
		{name: "empty object", body: `{}`, wantErr: "answered for another source"},
		{name: "another source", body: `{"source":"other","latestBucket":null}`, wantErr: "answered for another source"},
		{name: "cursor field absent", body: `{"source":"cpa-main"}`, wantErr: "answered without latestBucket"},
		{name: "a non-string cursor", body: `{"source":"cpa-main","latestBucket":123}`, wantErr: "neither an hour nor null"},
		{name: "the source only in another case", body: `{"Source":"cpa-main","latestBucket":null}`, wantErr: "answered for another source"},
		{name: "the cursor only in another case", body: `{"source":"cpa-main","LatestBucket":null}`, wantErr: "answered without latestBucket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, tc.body)
			}))
			defer srv.Close()
			c, _ := newTestClient(t, srv, testServiceKey)

			_, err := c.fetchState(context.Background())
			var rerr *ReceiverError
			if !errors.As(err, &rerr) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want a ReceiverError with %q", err, tc.wantErr)
			}
		})
	}
}

func TestFetchStateUnreadableBody(t *testing.T) {
	for _, body := range []string{`not json`, `null`, `["2026-11-29T10:00:00Z"]`} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, body)
			}))
			defer srv.Close()
			c, _ := newTestClient(t, srv, testServiceKey)

			_, err := c.fetchState(context.Background())
			if err == nil || !strings.Contains(err.Error(), "receiver state request returned an unreadable body") {
				t.Fatalf("err = %v, want an unreadable body error", err)
			}
		})
	}
}

func TestUploadSendsBodyAndReadsCounts(t *testing.T) {
	var gotBody map[string]any
	var gotReq *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReq = r.Clone(context.Background())
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &gotBody)
		writeJSON(w, http.StatusOK, `{"success":true,"source":"cpa-main","rowsReceived":3,"rowsChanged":2,"latestBucket":"2026-11-29T11:00:00Z"}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv, testServiceKey)

	req := uploadRequest{Source: "cpa-main", GeneratedAt: "2026-11-29T12:00:00.000Z", Checkpoint: "2026-11-29T11:00:00Z", Buckets: []uploadBucket{}, RowCount: 3}
	res, err := c.upload(context.Background(), sendAs(req))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if res.RowsReceived != 3 || res.RowsChanged != 2 {
		t.Fatalf("result = %+v", res)
	}
	if gotReq.Method != http.MethodPost || gotReq.URL.Path != receiverPath || gotReq.URL.RawQuery != "" {
		t.Fatalf("request = %s %s?%s", gotReq.Method, gotReq.URL.Path, gotReq.URL.RawQuery)
	}
	if gotReq.Header.Get("Authorization") != "Bearer "+testServiceKey || gotReq.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers = %v", gotReq.Header)
	}
	if gotBody["source"] != "cpa-main" || gotBody["checkpoint"] != "2026-11-29T11:00:00Z" {
		t.Fatalf("body = %v", gotBody)
	}
}

// TestUploadRejectsAnUnacknowledgedAnswer covers 200 answers that are not the
// contract's acknowledgement of this upload: none of them may count as sent.
func TestUploadRejectsAnUnacknowledgedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantErr string
	}{
		{name: "an error answered with 200", body: `{"success":false,"error":"maintenance"}`, wantErr: "receiver upload was not acknowledged (maintenance)"},
		{name: "empty object", body: `{}`, wantErr: "receiver upload was not acknowledged"},
		{name: "success as a string", body: `{"success":"true","source":"cpa-main","rowsReceived":3,"rowsChanged":0}`, wantErr: "receiver upload was not acknowledged"},
		{name: "another source", body: `{"success":true,"source":"other","rowsReceived":3,"rowsChanged":0}`, wantErr: "acknowledged for another source"},
		{name: "missing rowsReceived", body: `{"success":true,"source":"cpa-main","rowsChanged":0}`, wantErr: "acknowledged no rows of the 3 sent"},
		{name: "fewer rows received", body: `{"success":true,"source":"cpa-main","rowsReceived":2,"rowsChanged":0}`, wantErr: "acknowledged 2 rows of the 3 sent"},
		{name: "missing rowsChanged", body: `{"success":true,"source":"cpa-main","rowsReceived":3}`, wantErr: "without a valid rowsChanged"},
		{name: "negative rowsChanged", body: `{"success":true,"source":"cpa-main","rowsReceived":3,"rowsChanged":-1}`, wantErr: "without a valid rowsChanged"},
		{name: "more rows changed than received", body: `{"success":true,"source":"cpa-main","rowsReceived":3,"rowsChanged":4}`, wantErr: "reported 4 rows changed of the 3 received"},
		{name: "fractional count", body: `{"success":true,"source":"cpa-main","rowsReceived":2.5,"rowsChanged":0}`, wantErr: "unreadable body"},
		// encoding/json matches struct fields case-insensitively, so a struct
		// would let "Success" overwrite the contract's "success".
		{name: "a failure followed by another-case success", body: `{"success":false,"Success":true,"source":"cpa-main","rowsReceived":3,"rowsChanged":0}`, wantErr: "receiver upload was not acknowledged"},
		{name: "success only in another case", body: `{"SUCCESS":true,"source":"cpa-main","rowsReceived":3,"rowsChanged":0}`, wantErr: "receiver upload was not acknowledged"},
		{name: "the source only in another case", body: `{"success":true,"Source":"cpa-main","rowsReceived":3,"rowsChanged":0}`, wantErr: "acknowledged for another source"},
		{name: "rowsReceived overwritten in another case", body: `{"success":true,"source":"cpa-main","rowsReceived":2,"RowsReceived":3,"rowsChanged":0}`, wantErr: "acknowledged 2 rows of the 3 sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := sequenceServer(t, answer(http.StatusOK, tc.body))
			c, rec := newTestClient(t, srv, testServiceKey)

			_, err := c.upload(context.Background(), sendAs(uploadRequest{Source: "cpa-main", Buckets: []uploadBucket{}, RowCount: 3}))
			var rerr *ReceiverError
			if !errors.As(err, &rerr) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want a ReceiverError with %q", err, tc.wantErr)
			}
			if hits.Load() != 1 || len(rec.got()) != 0 {
				t.Fatalf("an unacknowledged upload was retried: hits = %d, sleeps = %v", hits.Load(), rec.got())
			}
		})
	}
}

// TestUploadRequiresTheCursorAtTheCheckpoint covers the acknowledgement of a
// checkpoint: the receiver moves its cursor to it and never back, so an
// answer whose latestBucket is missing, null or older did not record it.
func TestUploadRequiresTheCursorAtTheCheckpoint(t *testing.T) {
	const checkpoint = "2026-11-29T11:00:00Z"
	for _, tc := range []struct {
		name, checkpoint, latest string
		wantErr                  bool
	}{
		{name: "the checkpoint", checkpoint: checkpoint, latest: `"2026-11-29T11:00:00Z"`},
		{name: "a later cursor", checkpoint: checkpoint, latest: `"2026-11-29T12:00:00Z"`},
		{name: "the checkpoint with an offset", checkpoint: checkpoint, latest: `"2026-11-29T12:00:00+01:00"`},
		{name: "no checkpoint, null cursor", latest: `null`},
		{name: "no checkpoint, no cursor field"},
		{name: "null cursor", checkpoint: checkpoint, latest: `null`, wantErr: true},
		{name: "no cursor field", checkpoint: checkpoint, wantErr: true},
		{name: "an older cursor", checkpoint: checkpoint, latest: `"2026-11-29T10:00:00Z"`, wantErr: true},
		{name: "a cursor that is not an hour", checkpoint: checkpoint, latest: `"2026-11-29T11:30:00Z"`, wantErr: true},
		{name: "a non-string cursor", checkpoint: checkpoint, latest: `123`, wantErr: true},
		// time.Parse reads the impossible offset +00:60 as +01:00.
		{name: "a cursor with offset minute 60", checkpoint: checkpoint, latest: `"2026-11-29T12:00:00+00:60"`, wantErr: true},
		// time.Parse drops fraction digits past the ninth, so this instant,
		// after the hour, would read as the hour itself.
		{name: "a cursor a tenth of a nanosecond after the hour", checkpoint: checkpoint, latest: `"2026-11-29T11:00:00.0000000001Z"`, wantErr: true},
		{name: "a cursor with a one-digit hour", checkpoint: "2026-11-29T09:00:00Z", latest: `"2026-11-29T9:00:00Z"`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"success":true,"source":"cpa-main","rowsReceived":0,"rowsChanged":0`
			if tc.latest != "" {
				body += `,"latestBucket":` + tc.latest
			}
			srv, hits := sequenceServer(t, answer(http.StatusOK, body+`}`))
			c, _ := newTestClient(t, srv, testServiceKey)

			_, err := c.upload(context.Background(), sendAs(uploadRequest{Source: "cpa-main", Checkpoint: tc.checkpoint, Buckets: []uploadBucket{}}))
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("upload: %v", err)
				}
				return
			}
			var rerr *ReceiverError
			if !errors.As(err, &rerr) || !strings.Contains(err.Error(), "did not move its cursor to the checkpoint "+tc.checkpoint) {
				t.Fatalf("err = %v, want a ReceiverError about the cursor", err)
			}
			if hits.Load() != 1 {
				t.Fatalf("the upload was retried: hits = %d", hits.Load())
			}
		})
	}
}

// sequenceServer answers the i-th request with responses[i] (the last one
// repeats) and counts requests.
func sequenceServer(t *testing.T, responses ...func(w http.ResponseWriter)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		i := int(hits.Add(1)) - 1
		if i >= len(responses) {
			i = len(responses) - 1
		}
		responses[i](w)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func answer(status int, body string, headers ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		writeJSON(w, status, body)
	}
}

var okUpload = answer(http.StatusOK, `{"success":true,"source":"cpa-main","rowsReceived":0,"rowsChanged":0}`)

func TestRetryPolicy(t *testing.T) {
	httpDate := clientNow.Add(7 * time.Second).Format(http.TimeFormat)
	for _, tc := range []struct {
		name      string
		responses []func(w http.ResponseWriter)
		wantHits  int32
		wantSleep []time.Duration
		wantErr   string
		status    int
	}{
		{
			name:      "429 with numeric Retry-After",
			responses: []func(http.ResponseWriter){answer(429, `{}`, "Retry-After", "3"), okUpload},
			wantHits:  2, wantSleep: []time.Duration{3 * time.Second},
		},
		{
			name:      "429 with date Retry-After",
			responses: []func(http.ResponseWriter){answer(429, `{}`, "Retry-After", httpDate), okUpload},
			wantHits:  2, wantSleep: []time.Duration{7 * time.Second},
		},
		{
			name:      "429 without Retry-After waits the cap",
			responses: []func(http.ResponseWriter){answer(429, `{}`), okUpload},
			wantHits:  2, wantSleep: []time.Duration{60 * time.Second},
		},
		{
			name: "retryable 503 waits longer each time",
			responses: []func(http.ResponseWriter){
				answer(503, `{"error":"busy","retryable":true}`),
				answer(503, `{"error":"busy","retryable":true}`),
				answer(503, `{"error":"busy","retryable":true}`),
				okUpload,
			},
			wantHits: 4, wantSleep: []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second},
		},
		{
			name:      "503 marked retryable only in another case fails at once",
			responses: []func(http.ResponseWriter){answer(503, `{"error":"not configured","retryable":false,"Retryable":true}`)},
			wantHits:  1, wantErr: "receiver upload answered 503 (not configured)", status: 503,
		},
		{
			name:      "non-retryable 503 fails at once",
			responses: []func(http.ResponseWriter){answer(503, `{"error":"gateway usage is not configured"}`)},
			wantHits:  1, wantErr: "receiver upload answered 503 (gateway usage is not configured)", status: 503,
		},
		{
			name:      "401 fails at once",
			responses: []func(http.ResponseWriter){answer(401, `{"error":"unauthorized"}`)},
			wantHits:  1, wantErr: "receiver upload answered 401 (unauthorized)", status: 401,
		},
		{
			name: "400 keeps the error and at most ten string details",
			responses: []func(http.ResponseWriter){answer(400,
				`{"error":"invalid body","details":["d1",2,"d3","d4","d5","d6","d7","d8","d9","d10","d11"],"secret":"x"}`,
				"X-Debug", "header-value")},
			wantHits: 1, wantErr: "receiver upload answered 400 (invalid body: d1; d3; d4; d5; d6; d7; d8; d9; d10)", status: 400,
		},
		{
			name:      "400 with a non-JSON body",
			responses: []func(http.ResponseWriter){answer(400, `<html>bad</html>`)},
			wantHits:  1, wantErr: "receiver upload answered 400", status: 400,
		},
		{
			name:      "retry budget exhausted after five retries",
			responses: []func(http.ResponseWriter){answer(429, `{"error":"slow down"}`, "Retry-After", "1")},
			wantHits:  6,
			wantSleep: []time.Duration{time.Second, time.Second, time.Second, time.Second, time.Second},
			wantErr:   "receiver upload answered 429 (slow down)", status: 429,
		},
		{
			name:      "unreadable 2xx body",
			responses: []func(http.ResponseWriter){answer(200, `not json`)},
			wantHits:  1, wantErr: "receiver upload returned an unreadable body",
		},
		{
			name:      "null 2xx body",
			responses: []func(http.ResponseWriter){answer(200, `null`)},
			wantHits:  1, wantErr: "receiver upload returned an unreadable body",
		},
		{
			name:      "2xx body above the read limit",
			responses: []func(http.ResponseWriter){answer(200, `{"rowsChanged":1,"pad":"`+strings.Repeat("x", maxResponseBytes)+`"}`)},
			wantHits:  1, wantErr: "receiver upload returned an unreadable body: the response exceeds 65536 bytes", status: 200,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := sequenceServer(t, tc.responses...)
			c, rec := newTestClient(t, srv, testServiceKey)

			_, err := c.upload(context.Background(), sendAs(uploadRequest{Source: "cpa-main", Buckets: []uploadBucket{}}))
			if tc.wantErr == "" && err != nil {
				t.Fatalf("upload: %v", err)
			}
			if tc.wantErr != "" {
				var rerr *ReceiverError
				if !errors.As(err, &rerr) {
					t.Fatalf("err = %v, want a ReceiverError", err)
				}
				if rerr.Error() != tc.wantErr {
					t.Fatalf("err = %q\nwant  %q", rerr.Error(), tc.wantErr)
				}
				if rerr.Status != tc.status {
					t.Fatalf("status = %d, want %d", rerr.Status, tc.status)
				}
			}
			if got := hits.Load(); got != tc.wantHits {
				t.Fatalf("hits = %d, want %d", got, tc.wantHits)
			}
			if got := rec.got(); !equalDurations(got, tc.wantSleep) {
				t.Fatalf("sleeps = %v, want %v", got, tc.wantSleep)
			}
		})
	}
}

func equalDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{
		{"", 60 * time.Second},
		{"   ", 60 * time.Second},
		{"0", time.Second},
		{"1", time.Second},
		{" 30 ", 30 * time.Second},
		{"60", 60 * time.Second},
		{"61", 60 * time.Second},
		{"99999999999999999999999", 60 * time.Second},
		{"-5", 60 * time.Second},
		{"1.5", 60 * time.Second},
		{"soon", 60 * time.Second},
		{clientNow.Add(20 * time.Second).Format(http.TimeFormat), 20 * time.Second},
		{clientNow.Add(-time.Hour).Format(http.TimeFormat), time.Second},
		{clientNow.Add(time.Hour).Format(http.TimeFormat), 60 * time.Second},
	} {
		if got := retryAfter(tc.header, clientNow); got != tc.want {
			t.Errorf("retryAfter(%q) = %s, want %s", tc.header, got, tc.want)
		}
	}
}

func TestContextCancelledDuringRetryWait(t *testing.T) {
	srv, hits := sequenceServer(t, answer(429, `{}`, "Retry-After", "5"))
	c, _ := newTestClient(t, srv, testServiceKey)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var waited []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		waited = append(waited, d)
		cancel()
		return sleepContext(ctx, d) // returns at once: ctx is already done
	}

	_, err := c.upload(ctx, sendAs(uploadRequest{Source: "cpa-main", Buckets: []uploadBucket{}}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if hits.Load() != 1 || len(waited) != 1 || waited[0] != 5*time.Second {
		t.Fatalf("hits = %d, waited = %v", hits.Load(), waited)
	}
}

// TestUploadPreparesEveryAttempt covers a retry whose wait outlasts the hour:
// the request is built again before the retry, and the acknowledgement is
// checked against the request that retry sent, not the first one.
func TestUploadPreparesEveryAttempt(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		mu.Lock()
		bodies = append(bodies, body)
		posts++
		first := posts == 1
		mu.Unlock()
		if first {
			writeJSON(w, http.StatusTooManyRequests, `{}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"success":true,"source":"cpa-main","rowsReceived":2,"rowsChanged":2,"latestBucket":"2026-11-29T12:00:00Z"}`)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv, testServiceKey)

	prepared := []uploadRequest{
		{Source: "cpa-main", Checkpoint: "2026-11-29T12:00:00Z", Buckets: []uploadBucket{{Bucket: "2026-11-29T11:00:00Z"}}, RowCount: 5},
		{Source: "cpa-main", Checkpoint: "2026-11-29T12:00:00Z", Buckets: []uploadBucket{{Bucket: "2026-11-29T12:00:00Z"}}, RowCount: 2},
	}
	calls := 0
	res, err := c.upload(context.Background(), func() (uploadRequest, bool) {
		request := prepared[min(calls, len(prepared)-1)]
		calls++
		return request, true
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if calls != 2 || res.RowsReceived != 2 {
		t.Fatalf("prepare calls = %d, result = %+v", calls, res)
	}
	mu.Lock()
	defer mu.Unlock()
	retried, _ := bodies[1]["buckets"].([]any)
	if len(bodies) != 2 || len(retried) != 1 || retried[0].(map[string]any)["bucket"] != "2026-11-29T12:00:00Z" {
		t.Fatalf("bodies = %v, want the retry to carry the prepared again request", bodies)
	}
}

// TestUploadStopsWhenARetryHasNothingLeft covers a retry whose request has
// nothing left to send once prepared again: nothing more is sent, and the
// upload is not an error.
func TestUploadStopsWhenARetryHasNothingLeft(t *testing.T) {
	srv, hits := sequenceServer(t, answer(http.StatusTooManyRequests, `{}`), okUpload)
	c, rec := newTestClient(t, srv, testServiceKey)

	calls := 0
	res, err := c.upload(context.Background(), func() (uploadRequest, bool) {
		calls++
		return uploadRequest{Source: "cpa-main", Buckets: []uploadBucket{}}, calls == 1
	})
	if err != nil || res != (uploadResult{}) {
		t.Fatalf("upload = %+v, %v", res, err)
	}
	if hits.Load() != 1 || calls != 2 || len(rec.got()) != 1 {
		t.Fatalf("hits = %d, prepare calls = %d, sleeps = %v", hits.Load(), calls, rec.got())
	}
}

func TestAttemptTimeoutFailsWithoutRetry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, rec := newTestClient(t, srv, testServiceKey)
	c.timeout = 50 * time.Millisecond

	_, err := c.fetchState(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "timed out after 50ms") {
		t.Fatalf("err = %q", err)
	}
	if hits.Load() != 1 || len(rec.got()) != 0 {
		t.Fatalf("hits = %d, sleeps = %v", hits.Load(), rec.got())
	}
}

func TestRedirectsAreRefused(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		writeJSON(w, http.StatusOK, `{"latestBucket":null}`)
	}))
	defer target.Close()
	tlsTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		writeJSON(w, http.StatusOK, `{"latestBucket":null}`)
	}))
	defer tlsTarget.Close()

	for _, tc := range []struct {
		name     string
		location func(origin *httptest.Server) string
		tls      bool
	}{
		{name: "same host", location: func(origin *httptest.Server) string { return origin.URL + "/elsewhere" }},
		{name: "other host", location: func(*httptest.Server) string { return target.URL + receiverPath }},
		{name: "https to http", location: func(*httptest.Server) string { return target.URL + receiverPath }, tls: true},
		{name: "https to https", location: func(*httptest.Server) string { return tlsTarget.URL + receiverPath }, tls: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targetHits.Store(0)
			var originHits atomic.Int32
			var origin *httptest.Server
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originHits.Add(1)
				if r.URL.Path != receiverPath {
					targetHits.Add(1) // the same-host target
					writeJSON(w, http.StatusOK, `{"latestBucket":null}`)
					return
				}
				http.Redirect(w, r, tc.location(origin), http.StatusTemporaryRedirect)
			})
			if tc.tls {
				origin = httptest.NewTLSServer(handler)
			} else {
				origin = httptest.NewServer(handler)
			}
			defer origin.Close()

			hc := origin.Client()
			if tc.tls {
				// Trust both test certificates so only the redirect rule can stop the request.
				hc.Transport.(*http.Transport).TLSClientConfig.RootCAs.AddCert(tlsTarget.Certificate())
			}
			c, err := newReceiverClient(origin.URL, testServiceKey, "cpa-main", hc)
			if err != nil {
				t.Fatalf("newReceiverClient: %v", err)
			}
			rec := &recordedSleep{}
			c.sleep = rec.sleep

			_, err = c.fetchState(context.Background())
			if !errors.Is(err, errRedirectRefused) {
				t.Fatalf("err = %v, want a refused redirect", err)
			}
			if originHits.Load() != 1 || targetHits.Load() != 0 || len(rec.got()) != 0 {
				t.Fatalf("origin hits = %d, target hits = %d, sleeps = %v", originHits.Load(), targetHits.Load(), rec.got())
			}
		})
	}
}

func TestInjectedClientRedirectRuleIsOverridden(t *testing.T) {
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	c, err := newReceiverClient("https://billing.example.com", testServiceKey, "cpa-main", hc)
	if err != nil {
		t.Fatalf("newReceiverClient: %v", err)
	}
	if c.httpClient == hc {
		t.Fatal("the injected client must be copied, not shared")
	}
	if err := c.httpClient.CheckRedirect(nil, nil); !errors.Is(err, errRedirectRefused) {
		t.Fatalf("CheckRedirect = %v", err)
	}
	if hc.CheckRedirect(nil, nil) != nil {
		t.Fatal("the caller's client must not be modified")
	}
}

func TestNormalizeReceiverBaseURL(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		err  error
	}{
		{in: "https://billing.example.com", want: "https://billing.example.com"},
		{in: "  https://billing.example.com///  ", want: "https://billing.example.com"},
		{in: "HTTPS://Billing.Example.COM/base/", want: "https://billing.example.com/base"},
		{in: "https://billing.example.com:443/", want: "https://billing.example.com"},
		{in: "https://billing.example.com:8443/x", want: "https://billing.example.com:8443/x"},
		{in: "http://localhost:8787", want: "http://localhost:8787"},
		{in: "http://127.0.0.1:8787/", want: "http://127.0.0.1:8787"},
		{in: "http://[::1]:8787", want: "http://[::1]:8787"},
		{in: "http://[::1]", want: "http://[::1]"},
		{in: "http://LOCALHOST:80", want: "http://localhost"},
		{in: "https://billing.example.com:0443/", want: "https://billing.example.com"},
		{in: "https://billing.example.com:08443/x", want: "https://billing.example.com:8443/x"},
		{in: "https://billing.example.com:/x", want: "https://billing.example.com/x"},
		{in: "https://Bill_ing-1.xn--i-9bb.example./x", want: "https://bill_ing-1.xn--i-9bb.example./x"},
		{in: "https://[2001:DB8::1]:8443/", want: "https://[2001:db8::1]:8443"},
		{in: "", err: ErrReceiverURLRequired},
		{in: "   ", err: ErrReceiverURLRequired},
		{in: "billing.example.com", err: ErrReceiverURLInvalid},
		{in: "ftp://billing.example.com", err: ErrReceiverURLInvalid},
		{in: "https://", err: ErrReceiverURLInvalid},
		{in: "https:billing", err: ErrReceiverURLInvalid},
		{in: "https://billing.example.com:99999", err: ErrReceiverURLInvalid},
		{in: "https://bill ing.example.com", err: ErrReceiverURLInvalid},
		{in: "http://billing.example.com", err: ErrReceiverURLInsecure},
		{in: "http://10.0.0.5:8787", err: ErrReceiverURLInsecure},
		{in: "http://localhost.example.com", err: ErrReceiverURLInsecure},
		{in: "https://user:pass@billing.example.com", err: ErrReceiverURLUserinfo},
		{in: "https://user@billing.example.com", err: ErrReceiverURLUserinfo},
		{in: "http://user@localhost", err: ErrReceiverURLUserinfo},
		{in: "https://billing.example.com/?a=1", err: ErrReceiverURLQuery},
		{in: "https://billing.example.com/?", err: ErrReceiverURLQuery},
		{in: "https://billing.example.com/#top", err: ErrReceiverURLQuery},
		{in: "https://billing.example.com/#", err: ErrReceiverURLQuery},
		// Lower casing would store İ.example as i.example, another host
		// than the one typed (xn--i-9bb.example).
		{in: "https://İ.example/v1", err: ErrReceiverURLHost},
		{in: "https://bill%C3%A9.example.com", err: ErrReceiverURLHost},
		{in: "https://Kelvin.example.com", err: ErrReceiverURLHost},
		{in: "https://bill%25ing.example.com", err: ErrReceiverURLHost},
		{in: "https://a<b.example.com", err: ErrReceiverURLHost},
		{in: "https://bill$ing.example.com", err: ErrReceiverURLHost},
		{in: "https://[fe80::1%25en0]/v1/", err: ErrReceiverURLHost},
	} {
		got, err := normalizeReceiverBaseURL(tc.in)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("normalizeReceiverBaseURL(%q) err = %v, want %v", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("normalizeReceiverBaseURL(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestValidateSource(t *testing.T) {
	for _, ok := range []string{"a", "0", "cpa-main", "cpa-main-2", strings.Repeat("a", 32), "a-"} {
		if err := validateSource(ok); err != nil {
			t.Errorf("validateSource(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "CPA", "cpa_main", "cpa main", " cpa", strings.Repeat("a", 33), "cpa.main", "крипта"} {
		if !errors.Is(validateSource(bad), ErrInvalidSource) {
			t.Errorf("validateSource(%q) accepted", bad)
		}
	}
}

func TestNewReceiverClientValidates(t *testing.T) {
	if _, err := newReceiverClient("http://billing.example.com", testServiceKey, "cpa-main", nil); !errors.Is(err, ErrReceiverURLInsecure) {
		t.Fatalf("insecure URL: %v", err)
	}
	if _, err := newReceiverClient("https://u:p@billing.example.com", testServiceKey, "cpa-main", nil); !errors.Is(err, ErrReceiverURLUserinfo) {
		t.Fatalf("userinfo: %v", err)
	}
	if _, err := newReceiverClient("https://billing.example.com", "  ", "cpa-main", nil); !errors.Is(err, ErrServiceKeyRequired) {
		t.Fatalf("empty key: %v", err)
	}
	if _, err := newReceiverClient("https://billing.example.com", testServiceKey, "Bad", nil); !errors.Is(err, ErrInvalidSource) {
		t.Fatalf("bad source: %v", err)
	}
	c, err := newReceiverClient("https://billing.example.com/", testServiceKey, "cpa-main", nil)
	if err != nil || c.baseURL != "https://billing.example.com" || c.timeout != defaultRequestTimeout {
		t.Fatalf("client = %+v, %v", c, err)
	}
}

// longKey is longer than the error text limit so an echo of it always
// straddles the truncation point.
var longKey = "lk_" + strings.Repeat("Zq7", maxErrorTextBytes/3+40)

// assertNoKeyFragment fails when any 12-character slice of key appears in text.
func assertNoKeyFragment(t *testing.T, text, key string) {
	t.Helper()
	const window = 12
	for i := 0; i+window <= len(key); i++ {
		if strings.Contains(text, key[i:i+window]) {
			t.Fatalf("error text leaks the key fragment %q: %q", key[i:i+window], text)
		}
	}
}

func TestSanitizeError(t *testing.T) {
	if got := sanitizeError("auth with "+testServiceKey+" failed; again "+testServiceKey, testServiceKey); got != "auth with [redacted] failed; again [redacted]" {
		t.Fatalf("sanitizeError = %q", got)
	}
	if got := sanitizeError("key  padded  here", "  padded  "); got != "key[redacted]here" {
		t.Fatalf("padded key = %q", got)
	}
	if got := sanitizeError("trimmed padded here", "  padded  "); got != "trimmed [redacted] here" {
		t.Fatalf("trimmed key = %q", got)
	}
	if got := sanitizeError("plain", ""); got != "plain" {
		t.Fatalf("empty key = %q", got)
	}

	long := strings.Repeat("é", maxErrorTextBytes)
	got := sanitizeError(long, testServiceKey)
	if !strings.HasSuffix(got, "…") || len(got) > maxErrorTextBytes+len("…") || !strings.HasPrefix(long, strings.TrimSuffix(got, "…")) {
		t.Fatalf("truncation = %d bytes", len(got))
	}

	// The key straddles the cut: it must be redacted before truncating.
	text := strings.Repeat("x", maxErrorTextBytes-50) + longKey
	got = sanitizeError(text, longKey)
	assertNoKeyFragment(t, got, longKey)
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("redaction lost: %q", got)
	}
}

func TestKeyEchoedByServerIsRedacted(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "in error", body: `{"error":"bad key ` + longKey + `"}`},
		{name: "in details", body: `{"error":"invalid","details":["got ` + longKey + `","again ` + longKey + `"]}`},
		{name: "short prefix", body: `{"error":"k=` + longKey + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := sequenceServer(t, answer(400, tc.body))
			c, _ := newTestClient(t, srv, longKey)
			_, err := c.upload(context.Background(), sendAs(uploadRequest{Source: "cpa-main", Buckets: []uploadBucket{}}))
			if err == nil {
				t.Fatal("want an error")
			}
			if len(err.Error()) > maxErrorTextBytes+len("…") {
				t.Fatalf("error not truncated: %d bytes", len(err.Error()))
			}
			assertNoKeyFragment(t, err.Error(), longKey)
		})
	}
}

// failingTransport fails every request with an error that carries the key.
type failingTransport struct{ key string }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial failed while sending Bearer " + f.key + " to the receiver")
}

func TestKeyInTransportErrorIsRedacted(t *testing.T) {
	c, err := newReceiverClient("https://billing.example.com", longKey, "cpa-main", &http.Client{Transport: failingTransport{key: longKey}})
	if err != nil {
		t.Fatalf("newReceiverClient: %v", err)
	}
	rec := &recordedSleep{}
	c.sleep = rec.sleep
	_, err = c.fetchState(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "receiver state request failed: ") {
		t.Fatalf("err = %v", err)
	}
	assertNoKeyFragment(t, err.Error(), longKey)
	if len(rec.got()) != 0 {
		t.Fatalf("a network error must not be retried: %v", rec.got())
	}

	c, _ = newReceiverClient("https://billing.example.com", testServiceKey, "cpa-main", &http.Client{Transport: failingTransport{key: testServiceKey}})
	_, err = c.upload(context.Background(), sendAs(uploadRequest{Source: "cpa-main", Buckets: []uploadBucket{}}))
	if err == nil || strings.Contains(err.Error(), testServiceKey) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("err = %v", err)
	}
}

func TestDescribeReceiverError(t *testing.T) {
	for _, tc := range []struct {
		errValue any
		details  any
		want     string
	}{
		{nil, nil, ""},
		{"x", nil, "x"},
		{"", []any{"a"}, "a"},
		{42, []any{1, 2}, ""},
		{"x", "not a list", "x"},
		{"x", []any{"a", "b"}, "x: a; b"},
	} {
		if got := describeReceiverError(tc.errValue, tc.details); got != tc.want {
			t.Errorf("describeReceiverError(%v, %v) = %q, want %q", tc.errValue, tc.details, got, tc.want)
		}
	}
}

// sendAs prepares the same request for every attempt.
func sendAs(request uploadRequest) func() (uploadRequest, bool) {
	return func() (uploadRequest, bool) { return request, true }
}
