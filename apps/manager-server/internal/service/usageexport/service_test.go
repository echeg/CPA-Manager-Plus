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

// fakeReceiver serves the gateway-usage contract: the cursor on GET, a strict
// upload on POST. Uploads are decoded into the test-only contract structs.
type fakeReceiver struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	latest     *string
	failUpload func(w http.ResponseWriter) bool
	stateReqs  []*http.Request
	uploads    []contractRequest
	auths      []string
}

func newFakeReceiver(t *testing.T) *fakeReceiver {
	t.Helper()
	rcv := &fakeReceiver{t: t}
	rcv.srv = httptest.NewServer(http.HandlerFunc(rcv.serve))
	t.Cleanup(rcv.srv.Close)
	return rcv
}

func (r *fakeReceiver) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auths = append(r.auths, req.Header.Get("Authorization"))
	if req.URL.Path != receiverPath {
		r.t.Errorf("unexpected path %q", req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch req.Method {
	case http.MethodGet:
		r.stateReqs = append(r.stateReqs, req.Clone(context.Background()))
		latest := "null"
		if r.latest != nil {
			latest = `"` + *r.latest + `"`
		}
		writeJSON(w, http.StatusOK, `{"source":"cpa-main","latestBucket":`+latest+`,"lastUploadAt":null}`)
	case http.MethodPost:
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			r.t.Errorf("read upload: %v", err)
			return
		}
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
	st := &stateStore{}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)
	skippedHour := floorToHour(runNow).Add(-20*24*time.Hour - lookback)
	wantSkipped := formatBucket(skippedHour)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("capped run: %v", err)
	}
	if got := derefOr(loadStatus(t, st).BackfillFrom); got != wantSkipped {
		t.Fatalf("backfill_from after the capped run = %s, want %s", got, wantSkipped)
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

func TestNextBackfillFrom(t *testing.T) {
	early := time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)
	late := early.Add(48 * time.Hour)
	ref := func(t time.Time) *string { return bucketRef(t) }
	at := func(t time.Time) *time.Time { return &t }
	cases := []struct {
		name    string
		pending *string
		skipped *string
		failed  bool
		from    *time.Time
		want    *string
	}{
		{name: "nothing pending, not capped", want: nil},
		{name: "a capped run sets it", skipped: ref(late), want: ref(late)},
		{name: "a later skipped hour keeps the older one", pending: ref(early), skipped: ref(late), want: ref(early)},
		{name: "an earlier skipped hour replaces it", pending: ref(late), skipped: ref(early), want: ref(early)},
		{name: "a scheduled success keeps it", pending: ref(early), want: ref(early)},
		{name: "a manual success from that hour clears it", pending: ref(early), from: at(early), want: nil},
		{name: "a manual success from an earlier hour clears it", pending: ref(late), from: at(early), want: nil},
		{name: "a manual success from a later hour keeps it", pending: ref(early), from: at(late), want: ref(early)},
		{name: "a failed manual run keeps it", pending: ref(early), failed: true, from: at(early), want: ref(early)},
		{name: "an unreadable stored value is dropped", pending: stringRef("yesterday"), want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := nextBackfillFrom(tc.pending, RunSummary{FirstSkippedBucket: tc.skipped}, tc.failed, tc.from)
			if derefOr(got) != derefOr(tc.want) {
				t.Fatalf("got %s, want %s", derefOr(got), derefOr(tc.want))
			}
		})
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

func TestRunOnceUnreadablePreviousStatusIsOverwritten(t *testing.T) {
	logs := captureLogs(t)
	clock := newFakeClock(runNow)
	rcv := newFakeReceiver(t)
	st := &stateStore{loadErr: errors.New("database is locked")}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	var state storedState
	if err := json.Unmarshal(st.data, &state); err != nil {
		t.Fatalf("no status was written: %v (%q)", err, st.data)
	}
	if state.LastSuccessAt == nil || state.LastRun == nil || state.LastRun.Hours != 7 {
		t.Fatalf("status = %+v", state)
	}
	if !strings.Contains(logs.String(), "reading the previous run status failed") {
		t.Fatalf("the failed read was not logged: %q", logs.String())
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
	st := &stateStore{}
	svc := New(st, hourlyStub(windowStart, idleHours))
	svc.now = clock.now

	err := svc.runOnce(context.Background(), appmodel.UsageExportSettings{Source: "cpa-main"}, TriggerManual, nil)
	if !errors.Is(err, ErrReceiverURLRequired) {
		t.Fatalf("err = %v", err)
	}
	if state := loadStatus(t, st); !strings.Contains(state.LastError, "not configured") {
		t.Fatalf("status = %+v", state)
	}
}
