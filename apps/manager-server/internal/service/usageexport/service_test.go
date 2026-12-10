package usageexport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/pricing"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

// runNow is the fake clock's start: 20 minutes into an hour, so the current
// hour is 12:00 and the default window is 06:00..12:00 (seven hours).
var runNow = time.Date(2026, 3, 10, 12, 20, 0, 0, time.UTC)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// fakeClock advances one second on every reading and remembers the last one,
// so a test can tell which reading the run used for what.
type fakeClock struct {
	mu   sync.Mutex
	next time.Time
	last time.Time
}

func newFakeClock(start time.Time) *fakeClock { return &fakeClock{next: start} }

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = c.next
	c.next = c.next.Add(time.Second)
	return c.last
}

func (c *fakeClock) lastReading() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next = t
}

// analyticsFunc adapts a function to analyticsSource.
type analyticsFunc func(ctx context.Context, req monitoring.Request) (monitoring.Response, error)

func (f analyticsFunc) Analytics(ctx context.Context, req monitoring.Request) (monitoring.Response, error) {
	return f(ctx, req)
}

// recordingAnalytics records every request and the clock reading taken just
// before it, which is the read time the run must use for that hour.
type recordingAnalytics struct {
	inner analyticsSource
	clock *fakeClock

	mu       sync.Mutex
	requests []monitoring.Request
	readAt   map[int64]time.Time
}

func (r *recordingAnalytics) Analytics(ctx context.Context, req monitoring.Request) (monitoring.Response, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	if r.readAt == nil {
		r.readAt = map[int64]time.Time{}
	}
	r.readAt[req.FromMS] = r.clock.lastReading()
	r.mu.Unlock()
	return r.inner.Analytics(ctx, req)
}

func (r *recordingAnalytics) readTime(t *testing.T, bucket string) time.Time {
	t.Helper()
	hour, ok := parseHourBucket(bucket)
	if !ok {
		t.Fatalf("bad bucket %q", bucket)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.readAt[hour.UnixMilli()]
	if !ok {
		t.Fatalf("hour %s was never read", bucket)
	}
	return at
}

// fakeReceiver serves the gateway-usage contract (the cursor on GET, a strict
// upload on POST) and the alias contract (a strict snapshot on PUT to
// aliasPath). Uploads and alias snapshots are decoded into the test-only
// contract structs; every request is recorded in arrival order.
type fakeReceiver struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	latest     *string
	failState  func(w http.ResponseWriter) bool
	failUpload func(w http.ResponseWriter) bool
	stateReqs  []*http.Request
	uploads    []contractRequest
	auths      []string
	requests   []receivedRequest
	aliasPuts  []contractAliasRequest
	// aliasStatus and aliasAnswer replace the default alias answer (200 with
	// every alias stored) when set.
	aliasStatus int
	aliasAnswer string
	// onAlias runs after an alias snapshot is recorded and before it is
	// answered, outside the lock, so it may block on the request's context.
	onAlias func(req *http.Request)
}

// receivedRequest is one request the fake receiver saw.
type receivedRequest struct {
	method string
	path   string
	body   []byte
}

// contractAlias and contractAliasRequest are the receiver's alias contract,
// kept apart from the production types so a renamed member fails the test.
type contractAlias struct {
	KeyHash     string `json:"keyHash"`
	Alias       string `json:"alias"`
	UpdatedAtMs int64  `json:"updatedAtMs"`
}

type contractAliasRequest struct {
	Source         string          `json:"source"`
	GeneratedAt    string          `json:"generatedAt"`
	Aliases        []contractAlias `json:"aliases"`
	OtherKeyHashes []string        `json:"otherKeyHashes"`
}

func newFakeReceiver(t *testing.T) *fakeReceiver {
	t.Helper()
	rcv := &fakeReceiver{t: t}
	rcv.srv = httptest.NewServer(http.HandlerFunc(rcv.serve))
	t.Cleanup(rcv.srv.Close)
	return rcv
}

func (r *fakeReceiver) serve(w http.ResponseWriter, req *http.Request) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		r.t.Errorf("read request: %v", err)
		return
	}
	r.mu.Lock()
	r.auths = append(r.auths, req.Header.Get("Authorization"))
	r.requests = append(r.requests, receivedRequest{method: req.Method, path: req.URL.Path, body: raw})
	r.mu.Unlock()
	switch req.URL.Path {
	case receiverPath:
		r.serveUsage(w, req, raw)
	case aliasPath:
		r.serveAliases(w, req, raw)
	default:
		r.t.Errorf("unexpected path %q", req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (r *fakeReceiver) serveUsage(w http.ResponseWriter, req *http.Request, raw []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch req.Method {
	case http.MethodGet:
		r.stateReqs = append(r.stateReqs, req.Clone(context.Background()))
		if r.failState != nil && r.failState(w) {
			return
		}
		latest := "null"
		if r.latest != nil {
			latest = `"` + *r.latest + `"`
		}
		writeJSON(w, http.StatusOK, `{"source":"cpa-main","latestBucket":`+latest+`,"lastUploadAt":null}`)
	case http.MethodPost:
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var body contractRequest
		if err := dec.Decode(&body); err != nil {
			r.t.Errorf("upload breaks the contract: %v\n%s", err, raw)
		}
		r.uploads = append(r.uploads, body)
		if r.failUpload != nil && r.failUpload(w) {
			return
		}
		rows := 0
		for _, b := range body.Buckets {
			for _, k := range b.Keys {
				rows += len(k.Models)
			}
		}
		out, _ := json.Marshal(map[string]any{
			"success": true, "source": body.Source, "rowsReceived": rows,
			"rowsChanged": rows, "latestBucket": body.Checkpoint,
		})
		writeJSON(w, http.StatusOK, string(out))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// serveAliases records a strict alias snapshot and answers it with the
// configured status and answer.
func (r *fakeReceiver) serveAliases(w http.ResponseWriter, req *http.Request, raw []byte) {
	if req.Method != http.MethodPut {
		r.t.Errorf("alias request with method %s", req.Method)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var body contractAliasRequest
	if err := dec.Decode(&body); err != nil {
		r.t.Errorf("alias snapshot breaks the contract: %v\n%s", err, raw)
	}
	if body.Aliases == nil {
		r.t.Errorf("alias snapshot without an aliases array: %s", raw)
	}
	r.mu.Lock()
	r.aliasPuts = append(r.aliasPuts, body)
	status, answer, hook := r.aliasStatus, r.aliasAnswer, r.onAlias
	r.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	if status == 0 {
		status = http.StatusOK
	}
	if answer == "" {
		answer = fmt.Sprintf(`{"stored":%d,"removed":0,"rejected":0,"stale":false}`, len(body.Aliases))
	}
	writeJSON(w, status, answer)
}

// setAliasAnswer makes every later alias snapshot answer status and answer.
func (r *fakeReceiver) setAliasAnswer(status int, answer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aliasStatus, r.aliasAnswer = status, answer
}

func (r *fakeReceiver) gotAliasPuts() []contractAliasRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]contractAliasRequest(nil), r.aliasPuts...)
}

func (r *fakeReceiver) gotRequests() []receivedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedRequest(nil), r.requests...)
}

func (r *fakeReceiver) setLatest(bucket string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latest = &bucket
}

func (r *fakeReceiver) gotUploads() []contractRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]contractRequest(nil), r.uploads...)
}

func TestFakeReceiverRecordsTheAliasSnapshot(t *testing.T) {
	ctx := context.Background()
	rcv := newFakeReceiver(t)
	var hooked int
	rcv.mu.Lock()
	rcv.onAlias = func(req *http.Request) { hooked++ }
	rcv.mu.Unlock()
	c, err := newReceiverClient(rcv.srv.URL, testServiceKey, "cpa-main", rcv.srv.Client())
	if err != nil {
		t.Fatalf("newReceiverClient: %v", err)
	}
	c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }

	if _, err := c.fetchState(ctx); err != nil {
		t.Fatalf("fetch state: %v", err)
	}
	result, code, err := c.putAliases(ctx, aliasRequest{
		GeneratedAt:    testAliasAt,
		Aliases:        []aliasEntry{{KeyHash: testAliasHashA, Alias: "Team A", UpdatedAtMs: 1700000000000}},
		OtherKeyHashes: []string{testAliasHashB},
	})
	if err != nil || code != "" || result != (aliasResult{Stored: 1}) {
		t.Fatalf("default answer: result = %+v, code = %q, err = %v", result, code, err)
	}

	puts := rcv.gotAliasPuts()
	if len(puts) != 1 {
		t.Fatalf("alias snapshots = %d, want 1", len(puts))
	}
	put := puts[0]
	if put.Source != "cpa-main" || put.GeneratedAt != testAliasAt ||
		len(put.Aliases) != 1 || put.Aliases[0] != (contractAlias{KeyHash: testAliasHashA, Alias: "Team A", UpdatedAtMs: 1700000000000}) ||
		len(put.OtherKeyHashes) != 1 || put.OtherKeyHashes[0] != testAliasHashB {
		t.Fatalf("alias snapshot = %+v", put)
	}
	if hooked != 1 {
		t.Fatalf("onAlias ran %d times, want 1", hooked)
	}

	rcv.setAliasAnswer(http.StatusNotFound, `{"error":"not found"}`)
	if _, code, err := c.putAliases(ctx, aliasRequest{GeneratedAt: testAliasAt}); err != nil || code != aliasCodeNotSupported {
		t.Fatalf("configured 404: code = %q, err = %v", code, err)
	}
	rcv.setAliasAnswer(http.StatusOK, `{"stored":0,"removed":3,"rejected":1,"stale":true}`)
	result, code, err = c.putAliases(ctx, aliasRequest{GeneratedAt: testAliasAt})
	if err != nil || code != "" || result != (aliasResult{Removed: 3, Rejected: 1, Stale: true}) {
		t.Fatalf("configured answer: result = %+v, code = %q, err = %v", result, code, err)
	}

	puts = rcv.gotAliasPuts()
	if len(puts) != 3 || puts[1].Aliases == nil || len(puts[1].Aliases) != 0 || puts[1].OtherKeyHashes != nil {
		t.Fatalf("empty snapshots recorded as %+v", puts[1:])
	}
	requests := rcv.gotRequests()
	want := []receivedRequest{
		{method: http.MethodGet, path: receiverPath},
		{method: http.MethodPut, path: aliasPath},
		{method: http.MethodPut, path: aliasPath},
		{method: http.MethodPut, path: aliasPath},
	}
	if len(requests) != len(want) {
		t.Fatalf("requests = %d, want %d", len(requests), len(want))
	}
	for i, req := range requests {
		if req.method != want[i].method || req.path != want[i].path {
			t.Fatalf("request %d = %s %s, want %s %s", i, req.method, req.path, want[i].method, want[i].path)
		}
	}
	if !strings.Contains(string(requests[1].body), `"alias":"Team A"`) {
		t.Fatalf("recorded body = %s", requests[1].body)
	}
	rcv.mu.Lock()
	auths := append([]string(nil), rcv.auths...)
	rcv.mu.Unlock()
	for _, auth := range auths {
		if auth != "Bearer "+testServiceKey {
			t.Fatalf("authorization = %q", auth)
		}
	}
}

func (r *fakeReceiver) settings() appmodel.UsageExportSettings {
	return appmodel.UsageExportSettings{
		Enabled:         true,
		ReceiverBaseURL: r.srv.URL,
		ServiceKey:      testServiceKey,
		Source:          "cpa-main",
		IntervalMinutes: 5,
	}
}

// newTestService wires a service to the fake receiver, a fake clock and a
// sleep that never waits.
func newTestService(st settingsStore, analytics analyticsSource, rcv *fakeReceiver, clock *fakeClock) *Service {
	svc := New(st, analytics)
	svc.httpClient = rcv.srv.Client()
	svc.now = clock.now
	svc.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return svc
}

// exportEvent is one usage event of a client key (apiKey is the raw key;
// empty means traffic without a key) under one auth index.
func exportEvent(name string, at time.Time, apiKey, authIndex, model string, failed bool, input, output int64) usage.Event {
	var keyHash string
	if apiKey != "" {
		keyHash = sha256Hex(strings.TrimSpace(apiKey))
	}
	return usage.Event{
		EventHash:       sha256Hex("event-" + name),
		TimestampMS:     at.UnixMilli(),
		Timestamp:       at.UTC().Format(time.RFC3339Nano),
		Model:           model,
		Endpoint:        "POST /v1/chat/completions",
		Method:          "POST",
		Path:            "/v1/chat/completions",
		AuthIndex:       authIndex,
		Source:          "user@example.com",
		SourceHash:      sha256Hex("source-a"),
		APIKeyHash:      keyHash,
		AccountSnapshot: "user@example.com",
		InputTokens:     input,
		OutputTokens:    output,
		TotalTokens:     input + output,
		Failed:          failed,
		CreatedAtMS:     at.UnixMilli(),
	}
}

func loadStatus(t *testing.T, st settingsStore) storedState {
	t.Helper()
	state, err := loadState(context.Background(), st)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return state
}

func derefOr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestRunOnceEndToEnd(t *testing.T) {
	ctx := context.Background()
	db := testutil.NewStore(t, testutil.NewConfig(t))
	prices := map[string]store.ModelPrice{
		"model-a": {Prompt: 3, Completion: 15},
		"model-b": {Prompt: 1, Completion: 2},
	}
	if err := db.SaveModelPrices(ctx, prices); err != nil {
		t.Fatalf("save prices: %v", err)
	}

	h := func(hour int) time.Time { return time.Date(2026, 3, 10, hour, 0, 0, 0, time.UTC) }
	const keyA, keyB = "sk-client-a", "sk-client-b"
	events := []usage.Event{
		// 08:00 - exactly at the hour start and 1 ms before the next hour; the
		// second call failed with tokens and comes under another auth index.
		exportEvent("a-start", h(8), keyA, "auth-1", "model-a", false, 1000, 400),
		exportEvent("a-last-ms", h(9).Add(-time.Millisecond), keyA, "auth-2", "model-a", true, 2000, 100),
		exportEvent("a-model-b", h(8).Add(10*time.Minute), keyA, "auth-1", "model-b", false, 100, 10),
		// 09:00 - exactly at the next hour start.
		exportEvent("a-next-hour", h(9), keyA, "auth-1", "model-a", false, 500, 50),
		// 10:00 - an empty model and traffic without a client key.
		exportEvent("b-no-model", h(10).Add(5*time.Minute), keyB, "auth-3", "", false, 100, 20),
		exportEvent("no-key", h(10).Add(6*time.Minute), "", "auth-4", "model-a", false, 70, 7),
	}
	if _, err := db.InsertEvents(ctx, events); err != nil {
		t.Fatalf("insert events: %v", err)
	}

	clock := newFakeClock(runNow)
	analytics := &recordingAnalytics{inner: monitoring.New(db), clock: clock}
	rcv := newFakeReceiver(t)
	svc := newTestService(db.Settings, analytics, rcv, clock)

	if err := svc.runOnce(ctx, rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}

	// The cursor request.
	if len(rcv.stateReqs) != 1 {
		t.Fatalf("state requests = %d, want 1", len(rcv.stateReqs))
	}
	if got := rcv.stateReqs[0].URL.Query().Get("source"); got != "cpa-main" {
		t.Fatalf("cursor source = %q", got)
	}
	for i, auth := range rcv.auths {
		if auth != "Bearer "+testServiceKey {
			t.Fatalf("request %d authorization = %q", i, auth)
		}
	}

	// One analytics call per hour of the window, failed calls included.
	if len(analytics.requests) != 7 {
		t.Fatalf("analytics calls = %d, want 7", len(analytics.requests))
	}
	for i, req := range analytics.requests {
		wantFrom := h(6 + i).UnixMilli()
		if req.FromMS != wantFrom || req.ToMS != wantFrom+hourMS {
			t.Fatalf("analytics %d range = %d..%d, want %d..%d", i, req.FromMS, req.ToMS, wantFrom, wantFrom+hourMS)
		}
		if req.Filters.IncludeFailed != nil || !req.Include.APIKeyStats {
			t.Fatalf("analytics %d request = %+v", i, req)
		}
	}

	uploads := rcv.gotUploads()
	if len(uploads) != 1 {
		t.Fatalf("uploads = %d, want 1", len(uploads))
	}
	body := uploads[0]
	if body.Source != "cpa-main" || derefOr(body.Checkpoint) != "2026-03-10T12:00:00Z" {
		t.Fatalf("source/checkpoint = %q/%s", body.Source, derefOr(body.Checkpoint))
	}
	if want := formatGeneratedAt(analytics.readTime(t, "2026-03-10T08:00:00Z")); body.GeneratedAt != want {
		t.Fatalf("top-level generatedAt = %s, want %s (earliest read)", body.GeneratedAt, want)
	}

	cost := func(model string, input, output int64) float64 {
		return pricing.CostForModel(model, pricing.ModelTokens{InputTokens: input, OutputTokens: output}, prices)
	}
	modelRow := func(model string, calls, failed, input, output int64, costUSD float64) contractModel {
		return contractModel{Model: model, Calls: calls, FailedCalls: failed, InputTokens: input,
			OutputTokens: output, TotalTokens: input + output, CostUSD: costUSD}
	}
	type wantBucket struct {
		bucket string
		keys   []contractKey
	}
	want := []wantBucket{
		{"2026-03-10T08:00:00Z", []contractKey{{KeyHash: sha256Hex(keyA), Models: []contractModel{
			modelRow("model-a", 2, 1, 3000, 500, cost("model-a", 3000, 500)),
			modelRow("model-b", 1, 0, 100, 10, cost("model-b", 100, 10)),
		}}}},
		{"2026-03-10T09:00:00Z", []contractKey{{KeyHash: sha256Hex(keyA), Models: []contractModel{
			modelRow("model-a", 1, 0, 500, 50, cost("model-a", 500, 50)),
		}}}},
		{"2026-03-10T10:00:00Z", []contractKey{{KeyHash: sha256Hex(keyB), Models: []contractModel{
			modelRow("-", 1, 0, 100, 20, 0),
		}}}},
	}
	if len(body.Buckets) != len(want) {
		t.Fatalf("buckets = %+v, want %d entries", body.Buckets, len(want))
	}
	for i, w := range want {
		got := body.Buckets[i]
		if got.Bucket != w.bucket {
			t.Fatalf("bucket %d = %s, want %s", i, got.Bucket, w.bucket)
		}
		if got.Incomplete != nil {
			t.Fatalf("bucket %s marked incomplete", got.Bucket)
		}
		if wantAt := formatGeneratedAt(analytics.readTime(t, w.bucket)); got.GeneratedAt == nil || *got.GeneratedAt != wantAt {
			t.Fatalf("bucket %s generatedAt = %s, want %s", got.Bucket, derefOr(got.GeneratedAt), wantAt)
		}
		if len(got.Keys) != len(w.keys) {
			t.Fatalf("bucket %s keys = %+v, want %+v", got.Bucket, got.Keys, w.keys)
		}
		for k, wk := range w.keys {
			gk := got.Keys[k]
			if gk.KeyHash != wk.KeyHash || len(gk.Models) != len(wk.Models) {
				t.Fatalf("bucket %s key %d = %+v, want %+v", got.Bucket, k, gk, wk)
			}
			for m, wm := range wk.Models {
				gm := gk.Models[m]
				if math.Abs(gm.CostUSD-wm.CostUSD) > 1e-12 {
					t.Fatalf("bucket %s %s cost = %v, want %v", got.Bucket, wm.Model, gm.CostUSD, wm.CostUSD)
				}
				gm.CostUSD = wm.CostUSD
				if gm != wm {
					t.Fatalf("bucket %s row = %+v, want %+v", got.Bucket, gm, wm)
				}
			}
		}
	}
	if c := cost("model-a", 3000, 500); c <= 0 {
		t.Fatalf("seeded price yields cost %v; the fixture must be priced", c)
	}

	state := loadStatus(t, db.Settings)
	if state.LastSuccessAt == nil || state.LastFinishedAt == nil || state.LastError != "" {
		t.Fatalf("status = %+v", state)
	}
	run := state.LastRun
	if run == nil || run.Trigger != TriggerSchedule || run.Hours != 7 || run.RowsSent != 4 ||
		run.RowsChanged != 4 || run.SkippedKeys != 1 || run.InvalidRows != 0 || run.IncompleteHours != 0 ||
		run.FirstSkippedBucket != nil {
		t.Fatalf("last run = %+v", run)
	}

	// The receiver's cursor moved to 12:00; an hour later the next run starts
	// six hours before it and checkpoints the new current hour.
	rcv.setLatest("2026-03-10T12:00:00Z")
	clock.set(runNow.Add(time.Hour))
	if err := svc.runOnce(ctx, rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("second runOnce: %v", err)
	}
	uploads = rcv.gotUploads()
	if len(uploads) != 2 || derefOr(uploads[1].Checkpoint) != "2026-03-10T13:00:00Z" {
		t.Fatalf("second upload checkpoint = %+v", uploads)
	}
	if state := loadStatus(t, db.Settings); state.LastRun == nil || state.LastRun.Hours != 8 {
		t.Fatalf("second run status = %+v", state.LastRun)
	}
}

// hourlyStub answers analytics per hour with resp(hourIndex), where 0 is the
// first hour of the default window.
func hourlyStub(first time.Time, resp func(index int) (monitoring.Response, error)) analyticsFunc {
	return func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
		return resp(int((req.FromMS - first.UnixMilli()) / hourMS))
	}
}

var windowStart = floorToHour(runNow).Add(-lookback)

func idleHours(int) (monitoring.Response, error) { return monitoring.Response{}, nil }

func statRows(keyHash string, models ...monitoring.AccountModelStatRow) []monitoring.APIKeyStatRow {
	return []monitoring.APIKeyStatRow{{APIKeyHash: keyHash, Models: models}}
}

func TestRunOnceIdleHoursOnly(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	analytics := &recordingAnalytics{inner: hourlyStub(windowStart, idleHours), clock: clock}
	svc := newTestService(st, analytics, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	uploads := rcv.gotUploads()
	if len(uploads) != 1 || len(uploads[0].Buckets) != 0 || derefOr(uploads[0].Checkpoint) != "2026-03-10T12:00:00Z" {
		t.Fatalf("uploads = %+v", uploads)
	}
	if want := formatGeneratedAt(analytics.readTime(t, "2026-03-10T12:00:00Z")); uploads[0].GeneratedAt != want {
		t.Fatalf("generatedAt = %s, want the checkpoint hour's read time %s", uploads[0].GeneratedAt, want)
	}
	state := loadStatus(t, st)
	if state.LastSuccessAt == nil || state.LastRun.RowsSent != 0 || state.LastRun.Hours != 7 {
		t.Fatalf("status = %+v / %+v", state, state.LastRun)
	}
}

func TestRunOnceIncompleteHour(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	stub := hourlyStub(windowStart, func(i int) (monitoring.Response, error) {
		if i != 2 {
			return monitoring.Response{}, nil
		}
		return monitoring.Response{
			APIKeyStats: statRows(hashOf('a'), model("model-a", 3, 0.5)),
			Coverage:    &monitoring.AnalyticsCoverage{FidelityLimitations: []string{identityMetricsLimitation}},
		}, nil
	})
	svc := newTestService(st, stub, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	uploads := rcv.gotUploads()
	if len(uploads) != 1 || len(uploads[0].Buckets) != 1 {
		t.Fatalf("uploads = %+v", uploads)
	}
	b := uploads[0].Buckets[0]
	if b.Bucket != "2026-03-10T08:00:00Z" || b.Incomplete == nil || !*b.Incomplete || len(b.Keys) != 1 {
		t.Fatalf("bucket = %+v", b)
	}
	if derefOr(uploads[0].Checkpoint) != "2026-03-10T12:00:00Z" {
		t.Fatalf("an incomplete hour must not stop the checkpoint: %s", derefOr(uploads[0].Checkpoint))
	}
	run := loadStatus(t, st).LastRun
	if run.Trigger != TriggerManual || run.IncompleteHours != 1 || derefOr(run.FirstIncompleteBucket) != "2026-03-10T08:00:00Z" {
		t.Fatalf("last run = %+v", run)
	}
}

func TestRunOnceDropsInvalidRowAndSendsTheRest(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	stub := hourlyStub(windowStart, func(i int) (monitoring.Response, error) {
		if i != 3 {
			return monitoring.Response{}, nil
		}
		return monitoring.Response{APIKeyStats: statRows(hashOf('b'),
			model("model-bad", 1, math.NaN()), model("model-good", 2, 0.25))}, nil
	})
	svc := newTestService(st, stub, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	uploads := rcv.gotUploads()
	if len(uploads) != 1 || len(uploads[0].Buckets) != 1 {
		t.Fatalf("uploads = %+v", uploads)
	}
	models := uploads[0].Buckets[0].Keys[0].Models
	if len(models) != 1 || models[0].Model != "model-good" {
		t.Fatalf("models = %+v", models)
	}
	state := loadStatus(t, st)
	if state.LastSuccessAt == nil || state.LastRun.InvalidRows != 1 ||
		derefOr(state.LastRun.FirstInvalidBucket) != "2026-03-10T09:00:00Z" || state.LastRun.RowsSent != 1 {
		t.Fatalf("status = %+v / %+v", state, state.LastRun)
	}
}

func TestRunOnceCappedCatchUp(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	rcv.setLatest(formatBucket(floorToHour(runNow).Add(-20 * 24 * time.Hour)))
	st := &stateStore{}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	run := loadStatus(t, st).LastRun
	wantSkipped := formatBucket(floorToHour(runNow).Add(-20*24*time.Hour - lookback))
	if run.Hours != 14*24+1 || derefOr(run.FirstSkippedBucket) != wantSkipped {
		t.Fatalf("last run = %+v, want %d hours and first skipped %s", run, 14*24+1, wantSkipped)
	}
}

// TestRunOnceCapsACursorOlderThanTheReceiverAccepts covers a capped run whose
// receiver cursor is more than 400 days old: the skipped hours before the
// oldest accepted one can no longer be sent, so the summary and the log name
// that hour as the backfill start, never one a manual run is refused for, and
// the status stops naming it once it ages out.
func TestRunOnceCapsACursorOlderThanTheReceiverAccepts(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	rcv.setLatest(formatBucket(floorToHour(runNow).Add(-receiverMaxAge - 24*time.Hour)))
	st := &stateStore{}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	earliest := earliestAcceptedHour(runNow)
	state := loadStatus(t, st)
	if derefOr(state.LastRun.FirstSkippedBucket) != formatBucket(earliest) ||
		derefOr(state.BackfillFrom) != formatBucket(earliest) || !state.BackfillExpired {
		t.Fatalf("first skipped = %s, backfill from = %s, expired = %v, want %s twice and expired",
			derefOr(state.LastRun.FirstSkippedBucket), derefOr(state.BackfillFrom), state.BackfillExpired, formatBucket(earliest))
	}
	if _, err := planBuckets(runNow, nil, &earliest); err != nil {
		t.Fatalf("the named start hour is refused: %v", err)
	}
	if want := "hours from " + formatBucket(earliest) + " were not sent (the hours before it are older"; !strings.Contains(logs.String(), want) {
		t.Fatalf("log does not name the oldest accepted hour %q: %s", want, logs.String())
	}

	// After the turn of the hour that hour is refused as well.
	clock.set(floorToHour(runNow).Add(time.Hour + time.Minute))
	status, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.LastRun.FirstSkippedBucket != nil || derefOr(status.BackfillFrom) != formatBucket(earliest.Add(time.Hour)) {
		t.Fatalf("first skipped = %s, backfill from = %s, want none and %s",
			derefOr(status.LastRun.FirstSkippedBucket), derefOr(status.BackfillFrom), formatBucket(earliest.Add(time.Hour)))
	}
}

// TestRunOnceBackfillFromOutlivesLaterRuns covers the capped catch-up notice:
// the capped run names the first skipped hour in the log and in backfill_from;
// the next run is no longer capped (the receiver's cursor moved past the gap)
// but backfill_from stays; a manual run that starts later or fails keeps it;
// a successful manual run from that hour clears it.
func TestRunOnceBackfillFromOutlivesLaterRuns(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	rcv.setLatest(formatBucket(floorToHour(runNow).Add(-20 * 24 * time.Hour)))
	st := &stateStore{settings: rcv.settings()}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)
	skippedHour := floorToHour(runNow).Add(-20*24*time.Hour - lookback)
	wantSkipped := formatBucket(skippedHour)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("capped run: %v", err)
	}
	if got := derefOr(loadStatus(t, st).BackfillFrom); got != wantSkipped {
		t.Fatalf("backfill_from after the capped run = %s, want %s", got, wantSkipped)
	}
	// The gap ends where the capped window started.
	if got, want := derefOr(loadStatus(t, st).BackfillUntil), formatBucket(floorToHour(runNow).Add(-catchUpCap)); got != want {
		t.Fatalf("backfill_until after the capped run = %s, want %s", got, want)
	}
	for _, want := range []string{"first_skipped=" + wantSkipped, "backfill them with a manual run from that hour"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the log lacks %q: %q", want, logs.String())
		}
	}

	rcv.setLatest(formatBucket(floorToHour(runNow)))
	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("next scheduled run: %v", err)
	}
	state := loadStatus(t, st)
	if state.LastRun.FirstSkippedBucket != nil || derefOr(state.BackfillFrom) != wantSkipped {
		t.Fatalf("after an uncapped run: last_run = %+v, backfill_from = %s", state.LastRun, derefOr(state.BackfillFrom))
	}

	later := skippedHour.Add(time.Hour)
	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &later); err != nil {
		t.Fatalf("manual run from a later hour: %v", err)
	}
	if got := derefOr(loadStatus(t, st).BackfillFrom); got != wantSkipped {
		t.Fatalf("a manual run from a later hour cleared backfill_from: %s", got)
	}

	rcv.failUpload = func(w http.ResponseWriter) bool {
		writeJSON(w, http.StatusBadRequest, `{"error":"bad"}`)
		return true
	}
	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &skippedHour); err == nil {
		t.Fatal("the failing manual run succeeded")
	}
	if got := derefOr(loadStatus(t, st).BackfillFrom); got != wantSkipped {
		t.Fatalf("a failed manual run cleared backfill_from: %s", got)
	}

	rcv.failUpload = nil
	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &skippedHour); err != nil {
		t.Fatalf("manual backfill: %v", err)
	}
	if got := loadStatus(t, st).BackfillFrom; got != nil {
		t.Fatalf("a successful manual run from the skipped hour kept backfill_from = %s", *got)
	}
}

// TestRunOnceKeepsTheBackfillWhenTheReceiverChanged covers a manual backfill
// that was still sending to the previous receiver when the settings named
// another one: the gap was not sent to the receiver now configured, so the
// notice stays. A failed settings read keeps it too.
func TestRunOnceKeepsTheBackfillWhenTheReceiverChanged(t *testing.T) {
	skippedHour := floorToHour(runNow).Add(-20*24*time.Hour - lookback)
	pending, _ := json.Marshal(storedState{BackfillFrom: bucketRef(skippedHour)})
	for _, tc := range []struct {
		name   string
		change func(st *stateStore)
	}{
		{name: "another receiver URL", change: func(st *stateStore) { st.settings.ReceiverBaseURL = "https://billing.example.com" }},
		{name: "another source", change: func(st *stateStore) { st.settings.Source = "cpa-other" }},
		{name: "a failed settings read", change: func(st *stateStore) { st.settingsErr = errors.New("database is locked") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			rcv := newFakeReceiver(t)
			st := &stateStore{data: pending, settings: rcv.settings()}
			tc.change(st)
			svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, newFakeClock(runNow))

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &skippedHour); err != nil {
				t.Fatalf("manual backfill: %v", err)
			}
			state := loadStatus(t, st)
			if got := derefOr(state.BackfillFrom); got != formatBucket(skippedHour) {
				t.Fatalf("backfill_from = %q, want it kept", got)
			}
			if state.LastSuccessAt == nil || state.LastError != "" {
				t.Fatalf("the run itself is not recorded as a success: %+v", state)
			}
		})
	}
}

func TestNextBackfill(t *testing.T) {
	early := time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)
	late := early.Add(48 * time.Hour)
	// accepted is the oldest hour the receiver takes at runNow; aged is
	// already refused.
	accepted := earliestAcceptedHour(runNow)
	aged := accepted.Add(-30 * 24 * time.Hour)
	ref := func(t time.Time) *string { return bucketRef(t) }
	at := func(t time.Time) *time.Time { return &t }
	gap := func(from time.Time, until *time.Time) *backfillGap { return &backfillGap{from: from, until: until} }
	cases := []struct {
		name          string
		pending       *string
		pendingUntil  *string
		storedExpired bool
		added         *backfillGap
		sentFrom      *time.Time
		want          *string
		wantUntil     *string
		wantExpired   bool
		wantLost      bool
	}{
		{name: "nothing pending, not capped", want: nil},
		{name: "a capped run sets it", added: gap(late, at(late.Add(time.Hour))), want: ref(late), wantUntil: ref(late.Add(time.Hour))},
		{name: "a later skipped hour keeps the older one", pending: ref(early), added: gap(late, nil), want: ref(early)},
		{name: "an earlier skipped hour replaces it", pending: ref(late), added: gap(early, nil), want: ref(early)},
		{name: "a scheduled success keeps it", pending: ref(early), want: ref(early)},
		{name: "a manual success from that hour clears it", pending: ref(early), sentFrom: at(early), want: nil},
		{name: "a manual success from an earlier hour clears it", pending: ref(late), sentFrom: at(early), want: nil},
		{name: "a manual success from a later hour keeps it", pending: ref(early), sentFrom: at(late), want: ref(early), wantUntil: ref(late)},
		{name: "a manual success inside the gap ends it there", pending: ref(early), pendingUntil: ref(early.Add(2 * time.Hour)), sentFrom: at(early.Add(time.Hour)), want: ref(early), wantUntil: ref(early.Add(time.Hour))},
		{name: "a manual success after the gap keeps its end", pending: ref(early), pendingUntil: ref(early.Add(2 * time.Hour)), sentFrom: at(late), want: ref(early), wantUntil: ref(early.Add(2 * time.Hour))},
		{name: "an aged-out gap whose sent tail leaves only aged hours stays at the oldest accepted one", pending: ref(aged), pendingUntil: ref(accepted.Add(2 * time.Hour)), sentFrom: at(accepted.Add(time.Hour)), want: ref(accepted), wantUntil: ref(accepted.Add(time.Hour)), wantExpired: true},
		{name: "an unreadable stored value is dropped", pending: stringRef("yesterday"), want: nil},
		{name: "an aged-out pending hour moves to the oldest accepted one", pending: ref(aged), want: ref(accepted), wantExpired: true},
		{name: "a stored expired flag stays with the pending hour", pending: ref(accepted.Add(time.Hour)), storedExpired: true, want: ref(accepted.Add(time.Hour)), wantExpired: true},
		{name: "a manual success from the oldest accepted hour clears an aged-out one", pending: ref(aged), storedExpired: true, sentFrom: at(accepted), want: nil},
		{name: "an aged-out skipped hour is moved and marked", added: gap(aged, at(late)), want: ref(accepted), wantUntil: ref(late), wantExpired: true},
		{name: "a new gap after a cleared one is not expired", pending: ref(aged), storedExpired: true, sentFrom: at(accepted), added: gap(late, nil), want: ref(late)},
		{name: "an aged-out gap whose end is still accepted keeps its end", pending: ref(aged), pendingUntil: ref(accepted.Add(2 * time.Hour)), want: ref(accepted), wantUntil: ref(accepted.Add(2 * time.Hour)), wantExpired: true},
		{name: "a gap whose last hour is the oldest accepted one is kept", pending: ref(aged), pendingUntil: ref(accepted.Add(time.Hour)), want: ref(accepted), wantUntil: ref(accepted.Add(time.Hour)), wantExpired: true},
		{name: "a gap whose every hour aged out is lost", pending: ref(aged), pendingUntil: ref(accepted), want: nil, wantLost: true},
		{name: "a lost gap leaves a new capped gap alone", pending: ref(aged), pendingUntil: ref(accepted), added: gap(late, at(late.Add(time.Hour))), want: ref(late), wantUntil: ref(late.Add(time.Hour)), wantLost: true},
		{name: "merged gaps keep the oldest start and the newest end", pending: ref(early), pendingUntil: ref(early.Add(2 * time.Hour)), added: gap(late, at(late.Add(2*time.Hour))), want: ref(early), wantUntil: ref(late.Add(2 * time.Hour))},
		{name: "a merged gap with an unknown end has an unknown end", pending: ref(early), added: gap(late, at(late.Add(time.Hour))), want: ref(early)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := storedState{BackfillFrom: tc.pending, BackfillUntil: tc.pendingUntil, BackfillExpired: tc.storedExpired}
			got, lost := nextBackfill(state, tc.added, tc.sentFrom, runNow)
			var next storedState
			next.setBackfill(got)
			if derefOr(next.BackfillFrom) != derefOr(tc.want) || derefOr(next.BackfillUntil) != derefOr(tc.wantUntil) ||
				next.BackfillExpired != tc.wantExpired || lost != tc.wantLost {
				t.Fatalf("got %s until %s (expired %v, lost %v), want %s until %s (expired %v, lost %v)",
					derefOr(next.BackfillFrom), derefOr(next.BackfillUntil), next.BackfillExpired, lost,
					derefOr(tc.want), derefOr(tc.wantUntil), tc.wantExpired, tc.wantLost)
			}
		})
	}
}

// TestStatusMovesAnAgedOutBackfill covers the page's view of a pending
// backfill the receiver no longer accepts: it names the oldest hour a manual
// run can still start from, and that hour is accepted.
func TestStatusMovesAnAgedOutBackfill(t *testing.T) {
	clock := newFakeClock(runNow)
	aged := earliestAcceptedHour(runNow).Add(-time.Hour)
	stored, _ := json.Marshal(storedState{BackfillFrom: bucketRef(aged)})
	svc := New(&stateStore{data: stored}, hourlyStub(windowStart, idleHours))
	svc.now = clock.now

	status, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.BackfillExpired || derefOr(status.BackfillFrom) != formatBucket(earliestAcceptedHour(runNow)) {
		t.Fatalf("status = %+v", status.storedState)
	}
	hour, _ := parseHourBucket(*status.BackfillFrom)
	if _, err := planBuckets(runNow, nil, &hour); err != nil {
		t.Fatalf("the offered start hour is refused: %v", err)
	}
}

// TestStatusAndRunDropAFullyLostBackfill covers a gap whose last hour is
// older than the receiver accepts: nothing of it can be sent, so the page is
// not offered a start hour that would only resend delivered hours, and the
// next run drops it and logs the loss.
func TestStatusAndRunDropAFullyLostBackfill(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	accepted := earliestAcceptedHour(runNow)
	from, until := accepted.Add(-48*time.Hour), accepted
	stored, _ := json.Marshal(storedState{BackfillFrom: bucketRef(from), BackfillUntil: bucketRef(until), BackfillExpired: true})
	rcv := newFakeReceiver(t)
	st := &stateStore{data: stored, settings: rcv.settings()}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	status, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.BackfillFrom != nil || status.BackfillUntil != nil || status.BackfillExpired {
		t.Fatalf("a lost gap is still offered: %+v", status.storedState)
	}

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if state := loadStatus(t, st); state.BackfillFrom != nil || state.BackfillUntil != nil || state.BackfillExpired {
		t.Fatalf("the run kept a lost gap: %+v", state)
	}
	want := "every hour from " + formatBucket(from) + " to before " + formatBucket(until)
	if !strings.Contains(logs.String(), want) {
		t.Fatalf("the log lacks %q: %q", want, logs.String())
	}
}

// TestRunOnceDropsHoursThatAgeOutWhileReading covers a manual run from the
// oldest accepted hour whose reading outlasts the hour: the hour the receiver
// refuses by then is not sent (it would fail the first upload and every retry
// of it) and is reported, also when its only row was dropped as invalid, the
// rest is sent, and the backfill it was started for is done.
func TestRunOnceDropsHoursThatAgeOutWhileReading(t *testing.T) {
	cases := []struct {
		name string
		rows []monitoring.AccountModelStatRow
	}{
		{name: "an hour with rows to send", rows: []monitoring.AccountModelStatRow{model("m", 1, 0.01)}},
		{name: "an hour whose only row is invalid", rows: []monitoring.AccountModelStatRow{model("m", 1, math.NaN())}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			// A clock that stands still unless the stub moves it: reading
			// 9600 hours must not move it by itself.
			var mu sync.Mutex
			current := runNow
			now := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return current
			}
			rcv := newFakeReceiver(t)
			from := earliestAcceptedHour(runNow)
			pending, _ := json.Marshal(storedState{BackfillFrom: bucketRef(from), BackfillExpired: true})
			st := &stateStore{data: pending, settings: rcv.settings()}
			keyHash := sha256Hex("sk-aged")
			analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
				hour := time.UnixMilli(req.FromMS).UTC()
				switch {
				case hour.Equal(from):
					// Reading takes long: the next hour begins during the run.
					mu.Lock()
					current = floorToHour(runNow).Add(time.Hour + time.Minute)
					mu.Unlock()
					return monitoring.Response{APIKeyStats: statRows(keyHash, tc.rows...)}, nil
				case hour.Equal(from.Add(time.Hour)):
					return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01))}, nil
				}
				return monitoring.Response{}, nil
			})
			svc := newTestService(st, analytics, rcv, newFakeClock(runNow))
			svc.now = now

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
				t.Fatalf("runOnce: %v", err)
			}
			sent := map[string]bool{}
			for _, upload := range rcv.gotUploads() {
				for _, bucket := range upload.Buckets {
					sent[bucket.Bucket] = true
				}
			}
			if sent[formatBucket(from)] || !sent[formatBucket(from.Add(time.Hour))] {
				t.Fatalf("sent buckets = %v, want %s dropped and %s sent", sent, formatBucket(from), formatBucket(from.Add(time.Hour)))
			}
			state := loadStatus(t, st)
			if state.LastRun.ExpiredHours != 1 || state.LastRun.RowsSent != 1 || state.LastError != "" {
				t.Fatalf("last run = %+v, last error = %q", state.LastRun, state.LastError)
			}
			// The aged hour's own warnings would offer a start hour that is
			// refused.
			if state.LastRun.InvalidRows != 0 || state.LastRun.FirstInvalidBucket != nil {
				t.Fatalf("last run names the aged hour: %+v", state.LastRun)
			}
			if state.BackfillFrom != nil || state.BackfillExpired {
				t.Fatalf("the backfill was not completed: %+v", state)
			}
		})
	}
}

// TestRunOnceCountsHoursThatAgeOutBeforeAFailedRead covers a manual run from
// the oldest accepted hour that stops reading after the hour turned: nothing
// was sent, and the hour read first can no longer be, so it counts as expired
// and leaves the warnings.
func TestRunOnceCountsHoursThatAgeOutBeforeAFailedRead(t *testing.T) {
	cases := []struct {
		name   string
		cancel bool
	}{
		{name: "a failed read"},
		{name: "a cancelled run", cancel: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var mu sync.Mutex
			current := runNow
			now := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return current
			}
			rcv := newFakeReceiver(t)
			st := &stateStore{settings: rcv.settings()}
			from := earliestAcceptedHour(runNow)
			keyHash := sha256Hex("sk-aged")
			analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
				hour := time.UnixMilli(req.FromMS).UTC()
				if hour.Equal(from) {
					// Reading takes long: the next hour begins during the run.
					mu.Lock()
					current = floorToHour(runNow).Add(time.Hour + time.Minute)
					mu.Unlock()
					if tc.cancel {
						cancel()
					}
					return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01), model("n", 1, math.NaN()))}, nil
				}
				return monitoring.Response{}, errors.New("database is locked")
			})
			svc := newTestService(st, analytics, rcv, newFakeClock(runNow))
			svc.now = now

			if err := svc.runOnce(ctx, rcv.settings(), TriggerManual, &from); err == nil {
				t.Fatal("runOnce succeeded, want the run to stop")
			}
			if uploads := rcv.gotUploads(); len(uploads) != 0 {
				t.Fatalf("uploads = %+v, want none", uploads)
			}
			run := loadStatus(t, st).LastRun
			if run.ExpiredHours != 1 || run.InvalidRows != 0 || run.FirstInvalidBucket != nil {
				t.Fatalf("last run = %+v, want the aged hour counted as expired and out of the warnings", run)
			}
		})
	}
}

// TestRunOnceDropsHoursThatAgeOutWhileSending covers a manual run from the
// oldest accepted hour whose sending outlasts the hour: that hour has more
// rows than one request holds, and the hour turns between its requests. The
// rest of the aged hour is not sent (the receiver would refuse the whole
// request), the newer hours still are, and the partly sent hour counts once.
// Its invalid row leaves the warnings, which would offer it as a start hour
// that is refused; a newer hour's invalid row stays.
func TestRunOnceDropsHoursThatAgeOutWhileSending(t *testing.T) {
	captureLogs(t)
	var mu sync.Mutex
	current := runNow
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	rcv := newFakeReceiver(t)
	posts := 0
	rcv.failUpload = func(http.ResponseWriter) bool {
		posts++
		if posts == 1 {
			// The next hour begins while the first request is sent.
			mu.Lock()
			current = floorToHour(runNow).Add(time.Hour + time.Minute)
			mu.Unlock()
		}
		return false
	}
	from := earliestAcceptedHour(runNow)
	st := &stateStore{settings: rcv.settings()}
	keyHash := sha256Hex("sk-aged")
	busy := make([]monitoring.AccountModelStatRow, 250, 251)
	for m := range busy {
		busy[m] = model(fmt.Sprintf("model-%03d", m), 1, 0.01)
	}
	busy = append(busy, model("model-bad", 1, math.NaN()))
	analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
		switch hour := time.UnixMilli(req.FromMS).UTC(); {
		case hour.Equal(from):
			return monitoring.Response{APIKeyStats: statRows(keyHash, busy...)}, nil
		case hour.Equal(from.Add(time.Hour)):
			return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01), model("n", 1, math.NaN()))}, nil
		}
		return monitoring.Response{}, nil
	})
	svc := newTestService(st, analytics, rcv, newFakeClock(runNow))
	svc.now = now

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	uploads := rcv.gotUploads()
	if len(uploads) != 2 {
		t.Fatalf("uploads = %d, want 2", len(uploads))
	}
	if len(uploads[0].Buckets) != 1 || uploads[0].Buckets[0].Bucket != formatBucket(from) {
		t.Fatalf("first request = %+v, want the first 200 rows of %s", uploads[0].Buckets, formatBucket(from))
	}
	second := uploads[1]
	if len(second.Buckets) != 1 || second.Buckets[0].Bucket != formatBucket(from.Add(time.Hour)) {
		t.Fatalf("second request buckets = %+v, want only %s", second.Buckets, formatBucket(from.Add(time.Hour)))
	}
	if derefOr(second.Checkpoint) != formatBucket(runNow) {
		t.Fatalf("second request checkpoint = %s, want the current hour", derefOr(second.Checkpoint))
	}
	state := loadStatus(t, st)
	if state.LastRun.ExpiredHours != 1 || state.LastRun.RowsSent != 201 || state.LastError != "" {
		t.Fatalf("last run = %+v, last error = %q", state.LastRun, state.LastError)
	}
	if state.LastRun.InvalidRows != 1 || derefOr(state.LastRun.FirstInvalidBucket) != formatBucket(from.Add(time.Hour)) {
		t.Fatalf("invalid rows = %d, first = %s, want 1 at %s", state.LastRun.InvalidRows,
			derefOr(state.LastRun.FirstInvalidBucket), formatBucket(from.Add(time.Hour)))
	}
}

// TestRunOnceExpiryWhileSendingCoversHoursWithoutEntries covers hours that
// age out while a run sends and carry no rows of their own: an hour whose
// only rows were invalid. One completed by a request that was sent before it
// aged was sent; its invalid rows stay in the counts but its hour is not
// offered. One that aged before the request completing it was sent counts as
// expired, like an hour that aged while reading, and leaves the warnings.
func TestRunOnceExpiryWhileSendingCoversHoursWithoutEntries(t *testing.T) {
	from := earliestAcceptedHour(runNow)
	busy := make([]monitoring.AccountModelStatRow, 250)
	for m := range busy {
		busy[m] = model(fmt.Sprintf("model-%03d", m), 1, 0.01)
	}
	invalidOnly := []monitoring.AccountModelStatRow{model("bad", 1, math.NaN())}
	cases := []struct {
		name string
		// hours are the rows of the hours from the oldest accepted one on.
		hours        [][]monitoring.AccountModelStatRow
		rowsSent     int
		expiredHours int
		invalidRows  int
	}{
		{
			name:         "invalid-only hour sent before it aged",
			hours:        [][]monitoring.AccountModelStatRow{invalidOnly, busy},
			rowsSent:     200,
			expiredHours: 1,
			invalidRows:  1,
		},
		{
			name:         "invalid-only hour aged before its request was sent",
			hours:        [][]monitoring.AccountModelStatRow{busy, invalidOnly, {model("m", 1, 0.01)}},
			rowsSent:     201,
			expiredHours: 2,
			invalidRows:  0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			var mu sync.Mutex
			current := runNow
			now := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return current
			}
			rcv := newFakeReceiver(t)
			posts := 0
			rcv.failUpload = func(http.ResponseWriter) bool {
				posts++
				if posts == 1 {
					// Two more hours begin while the first request is sent:
					// both oldest hours age out.
					mu.Lock()
					current = floorToHour(runNow).Add(2*time.Hour + time.Minute)
					mu.Unlock()
				}
				return false
			}
			st := &stateStore{settings: rcv.settings()}
			keyHash := sha256Hex("sk-aged")
			analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
				index := int(time.UnixMilli(req.FromMS).UTC().Sub(from) / time.Hour)
				if index < len(tc.hours) {
					return monitoring.Response{APIKeyStats: statRows(keyHash, tc.hours[index]...)}, nil
				}
				return monitoring.Response{}, nil
			})
			svc := newTestService(st, analytics, rcv, newFakeClock(runNow))
			svc.now = now

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
				t.Fatalf("runOnce: %v", err)
			}
			for _, upload := range rcv.gotUploads()[1:] {
				for _, bucket := range upload.Buckets {
					if bucket.Bucket == formatBucket(from) || bucket.Bucket == formatBucket(from.Add(time.Hour)) {
						t.Fatalf("an aged hour was sent after it aged: %s", bucket.Bucket)
					}
				}
			}
			run := loadStatus(t, st).LastRun
			if run.RowsSent != tc.rowsSent || run.ExpiredHours != tc.expiredHours || run.InvalidRows != tc.invalidRows {
				t.Fatalf("rows sent = %d, expired hours = %d, invalid rows = %d, want %d, %d, %d",
					run.RowsSent, run.ExpiredHours, run.InvalidRows, tc.rowsSent, tc.expiredHours, tc.invalidRows)
			}
			if run.FirstInvalidBucket != nil {
				t.Fatalf("the run offers the aged hour %s", *run.FirstInvalidBucket)
			}
		})
	}
}

// TestRunOnceDropsHoursThatAgeOutWhileRetrying covers a retry whose wait
// outlasts the hour: the request is prepared again, without the hour that
// aged out meanwhile, so the receiver does not refuse it and the newer hours
// are still sent.
func TestRunOnceDropsHoursThatAgeOutWhileRetrying(t *testing.T) {
	captureLogs(t)
	var mu sync.Mutex
	current := runNow
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	rcv := newFakeReceiver(t)
	posts := 0
	rcv.failUpload = func(w http.ResponseWriter) bool {
		posts++
		if posts > 1 {
			return false
		}
		// The next hour begins while the run waits to retry.
		mu.Lock()
		current = floorToHour(runNow).Add(time.Hour + time.Minute)
		mu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, `{}`)
		return true
	}
	from := earliestAcceptedHour(runNow)
	st := &stateStore{settings: rcv.settings()}
	keyHash := sha256Hex("sk-aged")
	analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
		switch hour := time.UnixMilli(req.FromMS).UTC(); {
		case hour.Equal(from):
			return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01))}, nil
		case hour.Equal(from.Add(time.Hour)):
			return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01))}, nil
		}
		return monitoring.Response{}, nil
	})
	svc := newTestService(st, analytics, rcv, newFakeClock(runNow))
	svc.now = now

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	uploads := rcv.gotUploads()
	if len(uploads) != 2 || len(uploads[0].Buckets) != 2 {
		t.Fatalf("uploads = %+v, want one refused request of two hours and its retry", uploads)
	}
	retried := uploads[1]
	if len(retried.Buckets) != 1 || retried.Buckets[0].Bucket != formatBucket(from.Add(time.Hour)) {
		t.Fatalf("retried buckets = %+v, want only %s", retried.Buckets, formatBucket(from.Add(time.Hour)))
	}
	state := loadStatus(t, st)
	if state.LastRun.ExpiredHours != 1 || state.LastRun.RowsSent != 1 || state.LastError != "" {
		t.Fatalf("last run = %+v, last error = %q", state.LastRun, state.LastError)
	}
}

// TestRunOnceCountsHoursThatAgeOutBeforeAFailedUpload covers an upload the
// receiver refuses with a 429 while the oldest accepted hour is in it: the
// hour turns during the retry wait and shutdown cancels that wait, so no
// further attempt drops the aged hour. It was not sent and no run can send
// it now, so it counts as expired and leaves the warnings; the newer hour
// does not count.
func TestRunOnceCountsHoursThatAgeOutBeforeAFailedUpload(t *testing.T) {
	captureLogs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	current := runNow
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	rcv := newFakeReceiver(t)
	rcv.failUpload = func(w http.ResponseWriter) bool {
		writeJSON(w, http.StatusTooManyRequests, `{}`)
		return true
	}
	from := earliestAcceptedHour(runNow)
	st := &stateStore{settings: rcv.settings()}
	keyHash := sha256Hex("sk-aged")
	analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
		switch hour := time.UnixMilli(req.FromMS).UTC(); {
		case hour.Equal(from):
			return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01), model("n", 1, math.NaN()))}, nil
		case hour.Equal(from.Add(time.Hour)):
			return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01))}, nil
		}
		return monitoring.Response{}, nil
	})
	svc := newTestService(st, analytics, rcv, newFakeClock(runNow))
	svc.now = now
	svc.sleep = func(context.Context, time.Duration) error {
		// The next hour begins while the run waits to retry, and the service
		// stops.
		mu.Lock()
		current = floorToHour(runNow).Add(time.Hour + time.Minute)
		mu.Unlock()
		cancel()
		return ctx.Err()
	}

	if err := svc.runOnce(ctx, rcv.settings(), TriggerManual, &from); err == nil {
		t.Fatal("runOnce succeeded, want the cancelled retry to fail it")
	}
	if uploads := rcv.gotUploads(); len(uploads) != 1 || len(uploads[0].Buckets) != 2 {
		t.Fatalf("uploads = %+v, want one refused request of two hours", uploads)
	}
	run := loadStatus(t, st).LastRun
	if run.ExpiredHours != 1 || run.RowsSent != 0 || run.InvalidRows != 0 || run.FirstInvalidBucket != nil {
		t.Fatalf("last run = %+v, want the aged hour counted as expired and out of the warnings", run)
	}
}

// TestRunOnceAdvancesAStartHourThatAgedBeforePlanning covers a manual run
// accepted with the oldest accepted hour as its start, whose cursor read
// outlasts the hour: the run starts at the hour that is now the oldest
// accepted one instead of failing and sending nothing.
func TestRunOnceAdvancesAStartHourThatAgedBeforePlanning(t *testing.T) {
	logs := captureLogs(t)
	rcv := newFakeReceiver(t)
	st := &stateStore{settings: rcv.settings()}
	analytics := &recordingAnalytics{inner: hourlyStub(windowStart, idleHours)}
	clock := newFakeClock(floorToHour(runNow).Add(time.Hour + time.Minute))
	analytics.clock = clock
	svc := newTestService(st, analytics, rcv, clock)
	accepted := earliestAcceptedHour(runNow)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &accepted); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if first := analytics.requests[0].FromMS; first != accepted.Add(time.Hour).UnixMilli() {
		t.Fatalf("first hour read = %s, want %s", time.UnixMilli(first).UTC(), accepted.Add(time.Hour))
	}
	if state := loadStatus(t, st); state.LastError != "" || state.LastRun.Hours != int(receiverMaxAge/time.Hour) {
		t.Fatalf("last run = %+v, last error = %q", state.LastRun, state.LastError)
	}
	if !strings.Contains(logs.String(), "starting at "+formatBucket(accepted.Add(time.Hour))) {
		t.Fatalf("the moved start hour was not logged: %s", logs.String())
	}
}

// TestStatusDropsAgedWarningHours covers warning hours that aged out after
// the run: the page is not offered them as a start hour, and the counts stay.
func TestStatusDropsAgedWarningHours(t *testing.T) {
	earliest := earliestAcceptedHour(runNow)
	stored, _ := json.Marshal(storedState{LastRun: &RunSummary{
		InvalidRows: 2, FirstInvalidBucket: bucketRef(earliest.Add(-time.Hour)),
		IncompleteHours: 1, FirstIncompleteBucket: bucketRef(earliest),
	}})
	svc := New(&stateStore{data: stored}, hourlyStub(windowStart, idleHours))
	svc.now = newFakeClock(runNow).now

	status, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	run := status.LastRun
	if run.InvalidRows != 2 || run.FirstInvalidBucket != nil {
		t.Fatalf("invalid rows = %d, first = %s, want 2 without an hour", run.InvalidRows, derefOr(run.FirstInvalidBucket))
	}
	if run.IncompleteHours != 1 || derefOr(run.FirstIncompleteBucket) != formatBucket(earliest) {
		t.Fatalf("incomplete hours = %d, first = %s, want 1 at %s", run.IncompleteHours, derefOr(run.FirstIncompleteBucket), formatBucket(earliest))
	}
}

func TestDropExpired(t *testing.T) {
	earliest := earliestAcceptedHour(runNow)
	aged, kept := formatBucket(earliest.Add(-time.Hour)), formatBucket(earliest)
	entry := func(bucket string, rows int) uploadBucket {
		return uploadBucket{Bucket: bucket, Keys: []uploadKeyEntry{{KeyHash: hashOf('a'), Models: make([]uploadModelRow, rows)}}}
	}

	request := uploadRequest{Buckets: []uploadBucket{entry(aged, 3), entry(kept, 2)}, Checkpoint: kept, RowCount: 5}
	got := dropExpired(request, earliest)
	if len(got.Buckets) != 1 || got.Buckets[0].Bucket != kept || got.RowCount != 2 || got.Checkpoint != kept {
		t.Fatalf("got %+v", got)
	}
	if len(request.Buckets) != 2 {
		t.Fatal("the original request was changed")
	}

	got = dropExpired(uploadRequest{Buckets: []uploadBucket{entry(aged, 1)}, Checkpoint: aged, RowCount: 1}, earliest)
	if len(got.Buckets) != 0 || got.RowCount != 0 || got.Checkpoint != "" {
		t.Fatalf("an aged checkpoint was kept: %+v", got)
	}
}

func TestRunOnceFromOverridesTheWindow(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	from := floorToHour(runNow).Add(-30 * 24 * time.Hour)
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if run := loadStatus(t, st).LastRun; run.Hours != 30*24+1 || run.FirstSkippedBucket != nil {
		t.Fatalf("last run = %+v", run)
	}
}

// TestRunOnceSeveralUploads covers a run that needs more than one request:
// 150 rows in each of the hours 07, 08 and 09 make three requests of 200, 200
// and 50 rows. Requests are sent in order, each dated by its own earliest
// read, and a failed request stops the run before the next one, so the
// receiver's checkpoint never passes an hour that was not uploaded.
func TestRunOnceSeveralUploads(t *testing.T) {
	busy := func(i int) (monitoring.Response, error) {
		if i < 1 || i > 3 {
			return monitoring.Response{}, nil
		}
		models := make([]monitoring.AccountModelStatRow, 150)
		for m := range models {
			models[m] = model(fmt.Sprintf("model-%03d", m), 1, 0.01)
		}
		return monitoring.Response{APIKeyStats: statRows(hashOf('a'), models...)}, nil
	}
	rowCount := func(req contractRequest) int {
		rows := 0
		for _, b := range req.Buckets {
			for _, k := range b.Keys {
				rows += len(k.Models)
			}
		}
		return rows
	}

	t.Run("all requests succeed", func(t *testing.T) {
		clock := newFakeClock(runNow)
		rcv := newFakeReceiver(t)
		st := &stateStore{}
		analytics := &recordingAnalytics{inner: hourlyStub(windowStart, busy), clock: clock}
		svc := newTestService(st, analytics, rcv, clock)

		if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		uploads := rcv.gotUploads()
		if len(uploads) != 3 {
			t.Fatalf("uploads = %d, want 3", len(uploads))
		}
		wantRows := []int{200, 200, 50}
		wantCheckpoints := []string{"2026-03-10T07:00:00Z", "2026-03-10T08:00:00Z", "2026-03-10T12:00:00Z"}
		wantDated := []string{"2026-03-10T07:00:00Z", "2026-03-10T08:00:00Z", "2026-03-10T09:00:00Z"}
		for i, up := range uploads {
			if got := rowCount(up); got != wantRows[i] {
				t.Errorf("request %d rows = %d, want %d", i+1, got, wantRows[i])
			}
			if got := derefOr(up.Checkpoint); got != wantCheckpoints[i] {
				t.Errorf("request %d checkpoint = %s, want %s", i+1, got, wantCheckpoints[i])
			}
			if want := formatGeneratedAt(analytics.readTime(t, wantDated[i])); up.GeneratedAt != want {
				t.Errorf("request %d generatedAt = %s, want the read time of %s (%s)", i+1, up.GeneratedAt, wantDated[i], want)
			}
		}
		state := loadStatus(t, st)
		if state.LastSuccessAt == nil || state.LastError != "" ||
			state.LastRun.RowsSent != 450 || state.LastRun.RowsChanged != 450 {
			t.Fatalf("status = %+v / %+v", state, state.LastRun)
		}
	})

	t.Run("a failed request stops the run", func(t *testing.T) {
		clock := newFakeClock(runNow)
		rcv := newFakeReceiver(t)
		posts := 0
		rcv.failUpload = func(w http.ResponseWriter) bool {
			posts++
			if posts != 2 {
				return false
			}
			writeJSON(w, http.StatusBadRequest, `{"error":"invalid upload"}`)
			return true
		}
		st := &stateStore{}
		svc := newTestService(st, hourlyStub(windowStart, busy), rcv, clock)

		if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err == nil {
			t.Fatal("runOnce succeeded, want the second request's error")
		}
		uploads := rcv.gotUploads()
		if len(uploads) != 2 {
			t.Fatalf("uploads = %d, want 2: nothing may be sent after a failed request", len(uploads))
		}
		state := loadStatus(t, st)
		if !strings.Contains(state.LastError, "400") || state.LastSuccessAt != nil {
			t.Fatalf("status = %+v", state)
		}
		if state.LastRun.RowsSent != 200 || state.LastRun.RowsChanged != 200 {
			t.Fatalf("only the accepted request counts: %+v", state.LastRun)
		}
	})
}

func TestRunOnceReceiver401RecordsLastError(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	rcv.failUpload = func(w http.ResponseWriter) bool {
		writeJSON(w, http.StatusUnauthorized, `{"error":"invalid service key `+testServiceKey+`"}`)
		return true
	}
	earlier := runNow.Add(-time.Hour)
	previous, _ := json.Marshal(storedState{LastSuccessAt: &earlier})
	st := &stateStore{data: previous}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil)
	var recvErr *ReceiverError
	if !errors.As(err, &recvErr) || recvErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 receiver error", err)
	}
	state := loadStatus(t, st)
	if !strings.Contains(state.LastError, "401") {
		t.Fatalf("last_error = %q", state.LastError)
	}
	if state.LastSuccessAt == nil || !state.LastSuccessAt.Equal(earlier) {
		t.Fatalf("a failed run must keep the previous last_success_at: %v", state.LastSuccessAt)
	}
	if state.LastFinishedAt == nil || state.LastRun == nil {
		t.Fatalf("status = %+v", state)
	}
	for name, text := range map[string]string{"status": string(st.data), "logs": logs.String()} {
		if strings.Contains(text, testServiceKey) {
			t.Fatalf("%s carries the service key: %s", name, text)
		}
	}
	if !strings.Contains(logs.String(), "[usage-export] schedule run:") {
		t.Fatalf("missing run log line: %q", logs.String())
	}
}

func TestRunOnceMalformedCursorRecordsLastError(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	rcv.setLatest("2026-03-10T11:30:00Z")
	st := &stateStore{}
	analytics := &recordingAnalytics{inner: hourlyStub(windowStart, idleHours), clock: clock}
	svc := newTestService(st, analytics, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); !errors.Is(err, ErrMalformedLatestBucket) {
		t.Fatalf("err = %v, want ErrMalformedLatestBucket", err)
	}
	if len(analytics.requests) != 0 || len(rcv.gotUploads()) != 0 {
		t.Fatal("a run with a malformed cursor read or sent hours")
	}
	if state := loadStatus(t, st); state.LastError == "" || state.LastSuccessAt != nil {
		t.Fatalf("status = %+v", state)
	}
}

// TestRunOnceUnreadablePreviousStatusIsKept covers a failed read of the
// previous status: the run is not recorded over it, since it may hold the
// only record of a capped catch-up's gap.
func TestRunOnceUnreadablePreviousStatusIsKept(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	readErr := errors.New("database is locked")
	previous, _ := json.Marshal(storedState{BackfillFrom: stringRef("2026-02-01T00:00:00Z")})
	st := &stateStore{data: previous, loadErr: readErr}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); !errors.Is(err, readErr) {
		t.Fatalf("err = %v, want the status read error", err)
	}
	if !bytes.Equal(st.data, previous) {
		t.Fatalf("the previous status was overwritten: %s", st.data)
	}
	if !strings.Contains(logs.String(), "status was not saved") || !strings.Contains(logs.String(), "outcome=ok") {
		t.Fatalf("the run and the skipped status write were not logged: %q", logs.String())
	}
}

// TestRunOnceCappedRecordsTheGapBeforeUploading covers a capped catch-up:
// its first checkpoint moves the receiver's cursor past the gap, so the gap
// is stored before the first upload, and a run that cannot store it uploads
// nothing.
func TestRunOnceCappedRecordsTheGapBeforeUploading(t *testing.T) {
	cursor := formatBucket(floorToHour(runNow).Add(-20 * 24 * time.Hour))
	wantSkipped := formatBucket(floorToHour(runNow).Add(-20*24*time.Hour - lookback))

	t.Run("stored first", func(t *testing.T) {
		clock := newFakeClock(runNow)
		rcv := newFakeReceiver(t)
		rcv.setLatest(cursor)
		var uploadsAtSave []int
		var backfillAtSave []string
		st := &stateStore{onSave: func(data []byte) {
			var state storedState
			_ = json.Unmarshal(data, &state)
			uploadsAtSave = append(uploadsAtSave, len(rcv.gotUploads()))
			backfillAtSave = append(backfillAtSave, derefOr(state.BackfillFrom))
		}}
		svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

		if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		if len(uploadsAtSave) != 2 || uploadsAtSave[0] != 0 || backfillAtSave[0] != wantSkipped || backfillAtSave[1] != wantSkipped {
			t.Fatalf("saves: uploads before each = %v, backfill_from in each = %v; want the gap stored before any upload", uploadsAtSave, backfillAtSave)
		}
	})

	t.Run("a failed write uploads nothing", func(t *testing.T) {
		clock := newFakeClock(runNow)
		rcv := newFakeReceiver(t)
		rcv.setLatest(cursor)
		saveErr := errors.New("disk full")
		svc := newTestService(&stateStore{saveErr: saveErr}, hourlyStub(windowStart, idleHours), rcv, clock)

		if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); !errors.Is(err, saveErr) {
			t.Fatalf("err = %v, want the gap write error", err)
		}
		if uploads := rcv.gotUploads(); len(uploads) != 0 {
			t.Fatalf("a run that could not record its gap uploaded %d requests", len(uploads))
		}
	})
}

// TestRunOnceManualRunPastTheCursorKeepsIt covers a manual run that starts
// after the hour following the receiver's cursor: the hours in between were
// never sent, so no upload carries a checkpoint and the receiver's cursor
// stays for the scheduled runs to fill the gap.
func TestRunOnceManualRunPastTheCursorKeepsIt(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	rcv.setLatest("2026-03-05T00:00:00Z")
	st := &stateStore{}
	from := floorToHour(runNow).Add(-3 * time.Hour)
	stub := hourlyStub(from, func(i int) (monitoring.Response, error) {
		if i == 1 {
			return monitoring.Response{APIKeyStats: statRows(hashOf('a'), model("model-a", 1, 0.1))}, nil
		}
		return monitoring.Response{}, nil
	})
	svc := newTestService(st, stub, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	uploads := rcv.gotUploads()
	if len(uploads) != 1 || len(uploads[0].Buckets) != 1 || uploads[0].Buckets[0].Bucket != formatBucket(from.Add(time.Hour)) {
		t.Fatalf("uploads = %+v, want the one hour with rows", uploads)
	}
	if uploads[0].Checkpoint != nil {
		t.Fatalf("the upload carries checkpoint %s past unsent hours", *uploads[0].Checkpoint)
	}
	if run := loadStatus(t, st).LastRun; run.Hours != 4 || run.RowsSent != 1 {
		t.Fatalf("last run = %+v", run)
	}
}

// TestRunOnceFailedReadCountsOnlyTheHoursRead covers the hours of a run that
// stops at a failed read: only the hours actually read are reported, with the
// warnings found in them.
func TestRunOnceFailedReadCountsOnlyTheHoursRead(t *testing.T) {
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	stub := hourlyStub(windowStart, func(i int) (monitoring.Response, error) {
		switch i {
		case 0:
			return monitoring.Response{APIKeyStats: statRows(hashOf('a'), model("m", 1, 0.01), model("n", 1, math.NaN()))}, nil
		case 2:
			return monitoring.Response{}, errors.New("database is locked")
		}
		return monitoring.Response{}, nil
	})
	svc := newTestService(st, stub, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err == nil {
		t.Fatal("runOnce succeeded, want the read error")
	}
	run := loadStatus(t, st).LastRun
	if run.Hours != 2 {
		t.Fatalf("hours = %d, want the 2 hours read before the failure", run.Hours)
	}
	if run.InvalidRows != 1 || derefOr(run.FirstInvalidBucket) != formatBucket(windowStart) {
		t.Fatalf("invalid rows = %d, first = %s, want 1 at %s", run.InvalidRows, derefOr(run.FirstInvalidBucket), formatBucket(windowStart))
	}
}

func TestRunOnceAnalyticsErrorUploadsNothing(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	stub := hourlyStub(windowStart, func(i int) (monitoring.Response, error) {
		if i == 2 {
			return monitoring.Response{}, errors.New("database is locked; key " + testServiceKey)
		}
		return monitoring.Response{APIKeyStats: statRows(hashOf('a'), model("model-a", 1, 0.1))}, nil
	})
	svc := newTestService(st, stub, rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err == nil {
		t.Fatal("runOnce succeeded, want the analytics error")
	}
	if uploads := rcv.gotUploads(); len(uploads) != 0 {
		t.Fatalf("uploads = %+v, want none", uploads)
	}
	state := loadStatus(t, st)
	if !strings.Contains(state.LastError, "2026-03-10T08:00:00Z") || !strings.Contains(state.LastError, redactedMarker) ||
		strings.Contains(state.LastError, testServiceKey) || state.LastSuccessAt != nil {
		t.Fatalf("status = %+v", state)
	}
	if strings.Contains(logs.String(), testServiceKey) {
		t.Fatalf("logs carry the service key: %s", logs.String())
	}
}

func TestRunOnceCancelledMidRunPersistsLastError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{}
	stub := hourlyStub(windowStart, func(i int) (monitoring.Response, error) {
		if i == 1 {
			cancel()
			return monitoring.Response{}, ctx.Err()
		}
		return monitoring.Response{}, nil
	})
	svc := newTestService(st, stub, rcv, clock)

	err := svc.runOnce(ctx, rcv.settings(), TriggerSchedule, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	state := loadStatus(t, st)
	if state.LastError == "" || state.LastFinishedAt == nil || state.LastSuccessAt != nil {
		t.Fatalf("a cancelled run must still record its outcome: %+v", state)
	}
	if len(rcv.gotUploads()) != 0 {
		t.Fatal("a cancelled run uploaded")
	}
}

func TestRunOnceStatusSaveFailure(t *testing.T) {
	saveErr := errors.New("disk full")

	t.Run("failed run returns its own error", func(t *testing.T) {
		clock := newFakeClock(runNow)
		rcv := newFakeReceiver(t)
		rcv.failUpload = func(w http.ResponseWriter) bool {
			writeJSON(w, http.StatusUnauthorized, `{"error":"unauthorized"}`)
			return true
		}
		svc := newTestService(&stateStore{saveErr: saveErr}, hourlyStub(windowStart, idleHours), rcv, clock)
		err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil)
		var recvErr *ReceiverError
		if !errors.As(err, &recvErr) || errors.Is(err, saveErr) {
			t.Fatalf("err = %v, want the run's receiver error", err)
		}
	})

	t.Run("successful run returns the save error", func(t *testing.T) {
		clock := newFakeClock(runNow)
		rcv := newFakeReceiver(t)
		svc := newTestService(&stateStore{saveErr: saveErr}, hourlyStub(windowStart, idleHours), rcv, clock)
		err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil)
		if !errors.Is(err, saveErr) {
			t.Fatalf("err = %v, want the save error", err)
		}
		if len(rcv.gotUploads()) != 1 {
			t.Fatal("the upload must have happened before the status write")
		}
	})
}

func TestRunOnceUnconfiguredReceiverRecordsError(t *testing.T) {
	clock := newFakeClock(runNow)
	// The previous alias sync belongs to the receiver the stored settings
	// name, so only a sync that ran could replace it.
	previousAlias := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
	st := &stateStore{data: seededAliasState(t, previousAlias), settings: aliasTestSettings()}
	source := &fakeAliasSource{rows: aliasSyncRows()}
	keys, keyCalls := fakeClientKeys([]string{syncRawKey}, nil)
	svc := New(st, hourlyStub(windowStart, idleHours)).WithAliasSync(source, keys)
	svc.now = clock.now

	err := svc.runOnce(context.Background(), appmodel.UsageExportSettings{Source: "cpa-main"}, TriggerManual, nil)
	if !errors.Is(err, ErrReceiverURLRequired) {
		t.Fatalf("err = %v", err)
	}
	state := loadStatus(t, st)
	if !strings.Contains(state.LastError, "not configured") {
		t.Fatalf("status = %+v", state)
	}
	if source.reads() != 0 || *keyCalls != 0 {
		t.Fatalf("an unconfigured receiver still ran the alias sync: %d alias reads, %d key reads", source.reads(), *keyCalls)
	}
	if !reflect.DeepEqual(state.AliasSync, previousAlias) {
		t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previousAlias)
	}
}
