package usageexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// fakeAliasSource serves a fixed alias table and counts its reads.
type fakeAliasSource struct {
	mu     sync.Mutex
	rows   []appmodel.APIKeyAlias
	err    error
	calls  int
	onLoad func()
}

func (f *fakeAliasSource) LoadAPIKeyAliases(context.Context) ([]appmodel.APIKeyAlias, error) {
	f.mu.Lock()
	f.calls++
	hook := f.onLoad
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return f.rows, f.err
}

func (f *fakeAliasSource) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeClientKeys returns a client key reader with a fixed answer and a
// counter of its calls.
func fakeClientKeys(keys []string, err error) (func(context.Context) ([]string, error), *int) {
	calls := 0
	return func(context.Context) ([]string, error) {
		calls++
		return keys, err
	}, &calls
}

const (
	syncRawKey    = "sk-client-raw-key-0001"
	syncAliasText = "Team Alpha"
	syncAliasAt   = int64(1700000000000)
)

var (
	syncHashA = sha256Hex("sk-client-a")
	syncHashB = sha256Hex("sk-client-b")
)

// aliasSyncRows is a two-row alias table: one plain alias and one that is
// the raw key pasted as a name, which the filter drops.
func aliasSyncRows() []appmodel.APIKeyAlias {
	return []appmodel.APIKeyAlias{
		{APIKeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMS: syncAliasAt},
		{APIKeyHash: syncHashB, Alias: "copy of " + syncRawKey, UpdatedAtMS: syncAliasAt},
	}
}

// newAliasSyncService wires a service with alias sync over the fake receiver
// and a state store whose settings name that receiver.
func newAliasSyncService(t *testing.T, rcv *fakeReceiver, previous []byte) (*Service, *stateStore, *fakeAliasSource, *fakeClock) {
	t.Helper()
	clock := newFakeClock(runNow)
	st := &stateStore{data: previous, settings: rcv.settings()}
	source := &fakeAliasSource{rows: aliasSyncRows()}
	keys, _ := fakeClientKeys([]string{syncRawKey}, nil)
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock).WithAliasSync(source, keys)
	return svc, st, source, clock
}

func TestRunOnceSyncsAliasesAfterTheUploads(t *testing.T) {
	logs := captureLogs(t)
	rcv := newFakeReceiver(t)
	clock := newFakeClock(runNow)
	st := &stateStore{settings: rcv.settings()}
	var readAt, keysAt time.Time
	source := &fakeAliasSource{rows: aliasSyncRows()}
	source.onLoad = func() { readAt = clock.lastReading() }
	keys := func(context.Context) ([]string, error) {
		keysAt = clock.lastReading()
		return []string{syncRawKey}, nil
	}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock).WithAliasSync(source, keys)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}

	requests := rcv.gotRequests()
	if len(requests) < 3 {
		t.Fatalf("requests = %d, want GET, POSTs, PUT", len(requests))
	}
	if first := requests[0]; first.method != http.MethodGet || first.path != receiverPath {
		t.Fatalf("first request = %s %s, want the cursor GET", first.method, first.path)
	}
	for i, req := range requests[1 : len(requests)-1] {
		if req.method != http.MethodPost || req.path != receiverPath {
			t.Fatalf("request %d = %s %s, want a usage upload", i+1, req.method, req.path)
		}
	}
	if last := requests[len(requests)-1]; last.method != http.MethodPut || last.path != aliasPath {
		t.Fatalf("last request = %s %s, want the alias PUT", last.method, last.path)
	}

	puts := rcv.gotAliasPuts()
	if len(puts) != 1 {
		t.Fatalf("alias snapshots = %d, want 1", len(puts))
	}
	put := puts[0]
	wantAliases := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}}
	// The filtered row's hash and the configured key without an alias row.
	wantOther := []string{syncHashB, sha256Hex(syncRawKey)}
	slices.Sort(wantOther)
	if put.Source != "cpa-main" || !reflect.DeepEqual(put.Aliases, wantAliases) ||
		!reflect.DeepEqual(put.OtherKeyHashes, wantOther) {
		t.Fatalf("alias snapshot = %+v", put)
	}
	// generatedAt is the clock reading taken right after the alias read,
	// before the client keys are read.
	if want := formatGeneratedAt(readAt.Add(time.Second)); put.GeneratedAt != want || formatGeneratedAt(keysAt) != want {
		t.Fatalf("generatedAt = %s, want %s (alias read at %s, keys read after %s)", put.GeneratedAt, want, readAt, keysAt)
	}

	state := loadStatus(t, st)
	got := state.AliasSync
	if got == nil {
		t.Fatal("alias_sync was not recorded")
	}
	want := AliasSyncStatus{
		Outcome: AliasOutcomeOK, At: got.At, Sent: 1, Filtered: 1, Stored: 1,
		ReceiverBaseURL: rcv.srv.URL, Source: "cpa-main",
	}
	if *got != want || got.At.IsZero() {
		t.Fatalf("alias_sync = %+v, want %+v", *got, want)
	}
	if state.LastSuccessAt == nil || state.LastError != "" {
		t.Fatalf("usage status = %+v", state)
	}
	line := "[usage-export] alias sync: outcome=ok code=none sent=1 filtered=1 stored=1 removed=0 rejected=0"
	if !strings.Contains(logs.String(), line) {
		t.Fatalf("missing alias sync log line %q in %q", line, logs.String())
	}
}

func TestRunOnceAliasFailureLeavesTheUsageRunAlone(t *testing.T) {
	skippedHour := floorToHour(runNow).Add(-20 * 24 * time.Hour)
	previous, _ := json.Marshal(storedState{BackfillFrom: bucketRef(skippedHour)})
	for _, tc := range []struct {
		name   string
		status int
		answer string
		code   string
	}{
		{name: "older receiver", status: http.StatusNotFound, answer: `{"error":"not found"}`, code: "not_supported"},
		{name: "receiver not migrated", status: http.StatusServiceUnavailable, answer: `{"error":"not ready","retryable":false}`, code: "unavailable"},
		{name: "server error", status: http.StatusInternalServerError, answer: `{"error":"boom"}`, code: "http_500"},
		{name: "malformed answer", status: http.StatusOK, answer: `{"stored":"1","removed":0,"rejected":0,"stale":false}`, code: "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			rcv.setAliasAnswer(tc.status, tc.answer)
			svc, st, _, _ := newAliasSyncService(t, rcv, previous)

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
				t.Fatalf("runOnce = %v, want nil: an alias failure is not the run's error", err)
			}
			if len(rcv.gotAliasPuts()) != 1 {
				t.Fatalf("alias snapshots = %d, want 1", len(rcv.gotAliasPuts()))
			}
			uploads := rcv.gotUploads()
			if len(uploads) != 1 || derefOr(uploads[0].Checkpoint) != "2026-03-10T12:00:00Z" {
				t.Fatalf("uploads = %+v", uploads)
			}
			state := loadStatus(t, st)
			if state.LastError != "" || state.LastSuccessAt == nil || state.LastRun == nil || state.LastRun.Hours != 7 {
				t.Fatalf("usage status changed by the alias failure: %+v", state)
			}
			if derefOr(state.BackfillFrom) != formatBucket(skippedHour) {
				t.Fatalf("backfill_from = %q, want it kept", derefOr(state.BackfillFrom))
			}
			alias := state.AliasSync
			if alias == nil || alias.Outcome != AliasOutcomeWarning || alias.Code != tc.code ||
				alias.Sent != 0 || alias.Filtered != 1 || alias.Stored != 0 {
				t.Fatalf("alias_sync = %+v, want warning/%s", alias, tc.code)
			}
			if !strings.Contains(logs.String(), "alias sync: outcome=warning code="+tc.code) {
				t.Fatalf("missing warning log line: %q", logs.String())
			}
		})
	}
}

func TestRunOnceAliasOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		answer                    string
		outcome                   string
		code                      string
		stored, removed, rejected int64
	}{
		{name: "stale", answer: `{"stored":0,"removed":0,"rejected":0,"stale":true}`, outcome: AliasOutcomeStale},
		{name: "stale wins over rejected", answer: `{"stored":0,"removed":0,"rejected":1,"stale":true}`, outcome: AliasOutcomeStale, rejected: 1},
		{name: "rejected", answer: `{"stored":3,"removed":2,"rejected":1,"stale":false}`, outcome: AliasOutcomeWarning, code: "aliases_rejected", stored: 3, removed: 2, rejected: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			rcv.setAliasAnswer(http.StatusOK, tc.answer)
			svc, st, _, _ := newAliasSyncService(t, rcv, nil)

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, nil); err != nil {
				t.Fatalf("runOnce: %v", err)
			}
			alias := loadStatus(t, st).AliasSync
			if alias == nil || alias.Outcome != tc.outcome || alias.Code != tc.code || alias.Sent != 1 ||
				alias.Stored != tc.stored || alias.Removed != tc.removed || alias.Rejected != tc.rejected {
				t.Fatalf("alias_sync = %+v, want %s/%s with stored=%d removed=%d rejected=%d",
					alias, tc.outcome, tc.code, tc.stored, tc.removed, tc.rejected)
			}
			code := tc.code
			if code == "" {
				code = "none"
			}
			line := fmt.Sprintf("[usage-export] alias sync: outcome=%s code=%s sent=1 filtered=1 stored=%d removed=%d rejected=%d",
				tc.outcome, code, tc.stored, tc.removed, tc.rejected)
			if !strings.Contains(logs.String(), line) {
				t.Fatalf("missing log line %q in %q", line, logs.String())
			}
		})
	}
}

func TestRunOnceAliasSyncSkipsWithoutItsInputs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		aliasErr  error
		keysErr   error
		wantCode  string
		wantKeys  int
		wantReads int
	}{
		{name: "client keys unavailable", keysErr: errors.New("read CPA client keys: " + syncRawKey), wantCode: "client_keys_unavailable", wantKeys: 1, wantReads: 1},
		{name: "aliases unavailable", aliasErr: errors.New("database is locked"), wantCode: "aliases_unavailable", wantKeys: 0, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			clock := newFakeClock(runNow)
			st := &stateStore{settings: rcv.settings()}
			source := &fakeAliasSource{rows: aliasSyncRows(), err: tc.aliasErr}
			keys, keyCalls := fakeClientKeys([]string{syncRawKey}, tc.keysErr)
			svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock).WithAliasSync(source, keys)

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
				t.Fatalf("runOnce: %v", err)
			}
			if len(rcv.gotAliasPuts()) != 0 {
				t.Fatal("an alias snapshot was sent without its inputs")
			}
			if source.reads() != tc.wantReads || *keyCalls != tc.wantKeys {
				t.Fatalf("alias reads = %d, key reads = %d", source.reads(), *keyCalls)
			}
			state := loadStatus(t, st)
			alias := state.AliasSync
			if alias == nil || alias.Outcome != AliasOutcomeSkipped || alias.Code != tc.wantCode || alias.Sent != 0 {
				t.Fatalf("alias_sync = %+v, want skipped/%s", alias, tc.wantCode)
			}
			if state.LastSuccessAt == nil || state.LastError != "" {
				t.Fatalf("usage status = %+v", state)
			}
			if strings.Contains(logs.String(), syncRawKey) || strings.Contains(string(st.data), syncRawKey) {
				t.Fatalf("the read error leaked: %q", logs.String())
			}
		})
	}
}

func TestRunOnceFailedUsageRunStillSyncsAliases(t *testing.T) {
	captureLogs(t)
	rcv := newFakeReceiver(t)
	rcv.failUpload = func(w http.ResponseWriter) bool {
		writeJSON(w, http.StatusUnauthorized, `{"error":"unauthorized"}`)
		return true
	}
	svc, st, _, _ := newAliasSyncService(t, rcv, nil)

	err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil)
	var recvErr *ReceiverError
	if !errors.As(err, &recvErr) || recvErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want the usage run's 401", err)
	}
	if len(rcv.gotAliasPuts()) != 1 {
		t.Fatalf("alias snapshots = %d, want 1", len(rcv.gotAliasPuts()))
	}
	state := loadStatus(t, st)
	if !strings.Contains(state.LastError, "401") || state.LastSuccessAt != nil {
		t.Fatalf("usage status = %+v, want its own 401 error", state)
	}
	if state.AliasSync == nil || state.AliasSync.Outcome != AliasOutcomeOK {
		t.Fatalf("alias_sync = %+v, want ok", state.AliasSync)
	}
}

// TestRunOnceUnverifiedReceiverGetsNoAliases fails the state request, the
// only check that the URL is the receiver: the run sends no alias snapshot
// there and keeps the previous alias_sync.
func TestRunOnceUnverifiedReceiverGetsNoAliases(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter){
		"another source":    func(w http.ResponseWriter) { writeJSON(w, http.StatusOK, `{"source":"cpa-other","latestBucket":null}`) },
		"not a state":       func(w http.ResponseWriter) { writeJSON(w, http.StatusOK, `["not","a","state"]`) },
		"no latest bucket":  func(w http.ResponseWriter) { writeJSON(w, http.StatusOK, `{"source":"cpa-main"}`) },
		"server error":      func(w http.ResponseWriter) { writeJSON(w, http.StatusInternalServerError, `{"error":"boom"}`) },
		"wrong service key": func(w http.ResponseWriter) { writeJSON(w, http.StatusUnauthorized, `{"error":"unauthorized"}`) },
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			rcv.failState = func(w http.ResponseWriter) bool {
				answer(w)
				return true
			}
			previousAlias := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
			previousAlias.ReceiverBaseURL = rcv.srv.URL
			svc, st, source, _ := newAliasSyncService(t, rcv, seededAliasState(t, previousAlias))

			err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil)
			var recvErr *ReceiverError
			if !errors.As(err, &recvErr) {
				t.Fatalf("err = %v, want the state request's receiver error", err)
			}
			for _, req := range rcv.gotRequests() {
				if req.path == aliasPath {
					t.Fatalf("an alias snapshot was sent to an unverified receiver: %s", req.body)
				}
			}
			if source.reads() != 0 {
				t.Fatalf("the alias table was read %d times", source.reads())
			}
			state := loadStatus(t, st)
			if state.LastError == "" || state.LastSuccessAt != nil {
				t.Fatalf("usage status = %+v, want the state request's error", state)
			}
			if !reflect.DeepEqual(state.AliasSync, previousAlias) {
				t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previousAlias)
			}
			if !strings.Contains(logs.String(), "alias sync: not run, the receiver did not answer the state request") {
				t.Fatalf("missing not-run log line: %q", logs.String())
			}
		})
	}
}

func TestRunOnceCancelDuringAliasPutKeepsThePreviousStatus(t *testing.T) {
	captureLogs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rcv := newFakeReceiver(t)
	previousAlias := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
	previousAlias.ReceiverBaseURL = rcv.srv.URL
	previous := seededAliasState(t, previousAlias)
	rcv.mu.Lock()
	rcv.onAlias = func(req *http.Request) {
		cancel()
		<-req.Context().Done()
	}
	rcv.mu.Unlock()
	svc, st, _, _ := newAliasSyncService(t, rcv, previous)

	if err := svc.runOnce(ctx, rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce = %v, want nil: the usage run had finished", err)
	}
	state := loadStatus(t, st)
	if !reflect.DeepEqual(state.AliasSync, previousAlias) {
		t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previousAlias)
	}
	if state.LastSuccessAt == nil || state.LastFinishedAt == nil || state.LastRun == nil {
		t.Fatalf("the usage status was not recorded: %+v", state)
	}
}

// TestRunOnceCancelWhileReadingTheAliasInputsKeepsThePreviousStatus stops the
// run during each input read: the read error is the cancellation, not a
// missing input, so no skipped status replaces the previous one.
func TestRunOnceCancelWhileReadingTheAliasInputsKeepsThePreviousStatus(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(svc *Service, source *fakeAliasSource, cancel context.CancelFunc) *int
	}{
		{name: "alias read", setup: func(_ *Service, source *fakeAliasSource, cancel context.CancelFunc) *int {
			source.onLoad = cancel
			source.err = errors.New("context canceled")
			return nil
		}},
		{name: "client keys read", setup: func(svc *Service, source *fakeAliasSource, cancel context.CancelFunc) *int {
			calls := 0
			svc.WithAliasSync(source, func(ctx context.Context) ([]string, error) {
				calls++
				cancel()
				return nil, ctx.Err()
			})
			return &calls
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rcv := newFakeReceiver(t)
			previousAlias := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
			previousAlias.ReceiverBaseURL = rcv.srv.URL
			svc, st, source, _ := newAliasSyncService(t, rcv, seededAliasState(t, previousAlias))
			keyCalls := tc.setup(svc, source, cancel)

			if err := svc.runOnce(ctx, rcv.settings(), TriggerSchedule, nil); err != nil {
				t.Fatalf("runOnce = %v, want nil: the usage run had finished", err)
			}
			if keyCalls != nil && *keyCalls != 1 {
				t.Fatalf("client key reads = %d, want 1", *keyCalls)
			}
			if len(rcv.gotAliasPuts()) != 0 {
				t.Fatal("a cancelled alias sync sent a snapshot")
			}
			state := loadStatus(t, st)
			if !reflect.DeepEqual(state.AliasSync, previousAlias) {
				t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previousAlias)
			}
			if state.LastSuccessAt == nil || state.LastRun == nil {
				t.Fatalf("the usage status was not recorded: %+v", state)
			}
			if !strings.Contains(logs.String(), "alias sync: the run was cancelled") {
				t.Fatalf("missing cancellation log line: %q", logs.String())
			}
		})
	}
}

// TestRunOnceTooManyAliasesSendsNothing has one alias more than the receiver
// takes: a partial snapshot would delete the rest, so none is sent.
func TestRunOnceTooManyAliasesSendsNothing(t *testing.T) {
	logs := captureLogs(t)
	rcv := newFakeReceiver(t)
	svc, st, source, _ := newAliasSyncService(t, rcv, nil)
	rows := make([]appmodel.APIKeyAlias, 0, maxAliasEntries+1)
	for i := range maxAliasEntries + 1 {
		rows = append(rows, appmodel.APIKeyAlias{
			APIKeyHash:  sha256Hex(fmt.Sprintf("sk-client-%d", i)),
			Alias:       fmt.Sprintf("Team %d", i),
			UpdatedAtMS: syncAliasAt,
		})
	}
	source.rows = rows

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if len(rcv.gotAliasPuts()) != 0 {
		t.Fatal("a snapshot over the receiver's limit was sent")
	}
	state := loadStatus(t, st)
	if state.AliasSync == nil {
		t.Fatal("alias_sync was not recorded")
	}
	got := *state.AliasSync
	want := AliasSyncStatus{
		Outcome: AliasOutcomeSkipped, Code: "too_many_aliases", At: got.At,
		ReceiverBaseURL: rcv.srv.URL, Source: "cpa-main",
	}
	if got != want || got.At.IsZero() {
		t.Fatalf("alias_sync = %+v, want %+v", got, want)
	}
	if state.LastSuccessAt == nil || state.LastError != "" {
		t.Fatalf("usage status = %+v", state)
	}
	if !strings.Contains(logs.String(), "alias sync: outcome=skipped code=too_many_aliases sent=0") {
		t.Fatalf("missing skipped log line: %q", logs.String())
	}
}

func TestRunOnceWithoutAliasSyncSendsNoAliases(t *testing.T) {
	rcv := newFakeReceiver(t)
	clock := newFakeClock(runNow)
	st := &stateStore{settings: rcv.settings()}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if len(rcv.gotAliasPuts()) != 0 {
		t.Fatal("a service without WithAliasSync sent an alias snapshot")
	}
	if state := loadStatus(t, st); state.AliasSync != nil || state.LastSuccessAt == nil {
		t.Fatalf("status = %+v", state)
	}
}

func TestSyncAliasesDoesNotRunForACancelledRun(t *testing.T) {
	rcv := newFakeReceiver(t)
	svc, _, source, _ := newAliasSyncService(t, rcv, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if got := svc.syncAliases(ctx, rcv.settings()); got != nil {
		t.Fatalf("syncAliases = %+v, want nil", got)
	}
	if source.reads() != 0 || len(rcv.gotRequests()) != 0 {
		t.Fatalf("a cancelled run read %d times and sent %d requests", source.reads(), len(rcv.gotRequests()))
	}
}

func TestRunOnceAliasSyncLeaksNoSecrets(t *testing.T) {
	logs := captureLogs(t)
	rcv := newFakeReceiver(t)
	tokenAlias := "ghp_" + strings.Repeat("Z", 36)
	rows := []appmodel.APIKeyAlias{
		{APIKeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMS: syncAliasAt},
		{APIKeyHash: syncHashB, Alias: tokenAlias, UpdatedAtMS: syncAliasAt},
	}
	// The receiver's error echoes the aliases, a hash and the raw key.
	echo := `{"error":"bad alias ` + syncAliasText + `","details":"` + syncHashA + ` ` + tokenAlias + ` ` + syncRawKey + `"}`
	rcv.setAliasAnswer(http.StatusBadRequest, echo)
	clock := newFakeClock(runNow)
	st := &stateStore{settings: rcv.settings()}
	keys, _ := fakeClientKeys([]string{syncRawKey}, nil)
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock).
		WithAliasSync(&fakeAliasSource{rows: rows}, keys)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	puts := rcv.gotAliasPuts()
	if len(puts) != 1 || len(puts[0].Aliases) != 1 || puts[0].Aliases[0].Alias != syncAliasText {
		t.Fatalf("alias snapshots = %+v, want only the plain alias", puts)
	}
	state := loadStatus(t, st)
	if state.AliasSync == nil || state.AliasSync.Code != "http_400" || state.AliasSync.Filtered != 1 {
		t.Fatalf("alias_sync = %+v", state.AliasSync)
	}
	for name, text := range map[string]string{"logs": logs.String(), "status": string(st.data)} {
		for _, secret := range []string{syncAliasText, tokenAlias, syncHashA, syncHashB, syncRawKey} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s carries %q: %s", name, secret, text)
			}
		}
	}
}
