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
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

// fakeAliasSource serves a fixed alias table and admin credential and counts
// the alias reads. Without admin set it has no admin credential.
type fakeAliasSource struct {
	mu       sync.Mutex
	rows     []appmodel.APIKeyAlias
	err      error
	calls    int
	onLoad   func()
	admin    *appmodel.AdminCredential
	adminErr error
}

func (f *fakeAliasSource) LoadAdminCredential(context.Context) (appmodel.AdminCredential, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.adminErr != nil {
		return appmodel.AdminCredential{}, false, f.adminErr
	}
	if f.admin == nil {
		return appmodel.AdminCredential{}, false, nil
	}
	return *f.admin, true, nil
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

// fakeClientKeys returns a client key reader with a fixed answer, read with
// syncManagementKey, and a counter of its calls.
func fakeClientKeys(keys []string, err error) (func(context.Context) (CPAKeys, error), *int) {
	calls := 0
	return func(context.Context) (CPAKeys, error) {
		calls++
		if err != nil {
			return CPAKeys{}, err
		}
		return CPAKeys{ClientKeys: keys, ManagementKey: syncManagementKey}, nil
	}, &calls
}

const (
	// syncManagementKey is short and not token-like, so only the secret
	// check catches it.
	syncManagementKey = "mgmt pass 42"
	syncRawKey        = "sk-client-raw-key-0001"
	syncAliasText     = "Team Alpha"
	syncAliasAt       = int64(1700000000000)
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
	keys := func(context.Context) (CPAKeys, error) {
		keysAt = clock.lastReading()
		return CPAKeys{ClientKeys: []string{syncRawKey}, ManagementKey: syncManagementKey}, nil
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
	if state.AliasSync == nil {
		t.Fatal("alias_sync was not recorded")
	}
	got := *state.AliasSync
	want := AliasSyncStatus{
		Outcome: AliasOutcomeOK, At: got.At, Sent: 1, Filtered: 1, Stored: 1,
		ReceiverBaseURL: rcv.srv.URL, Source: "cpa-main",
	}
	if got != want || got.At.IsZero() {
		t.Fatalf("alias_sync = %+v, want %+v", got, want)
	}
	if state.LastSuccessAt == nil || state.LastError != "" {
		t.Fatalf("usage status = %+v", state)
	}
	line := "[usage-export] alias sync: outcome=ok code=none sent=1 filtered=1 stored=1 removed=0 rejected=0"
	if !strings.Contains(logs.String(), line) {
		t.Fatalf("missing alias sync log line %q in %q", line, logs.String())
	}
}

// TestRunOnceFiltersTheSecretsTheSyncHolds pastes the Management Key the
// client keys were read with and the receiver service key as aliases: neither
// reaches the receiver, as an alias or as a hash.
func TestRunOnceFiltersTheSecretsTheSyncHolds(t *testing.T) {
	rcv := newFakeReceiver(t)
	svc, st, source, _ := newAliasSyncService(t, rcv, nil)
	hashM, hashS := sha256Hex("key-m"), sha256Hex("key-s")
	source.rows = append(aliasSyncRows(),
		appmodel.APIKeyAlias{APIKeyHash: hashM, Alias: syncManagementKey, UpdatedAtMS: syncAliasAt},
		appmodel.APIKeyAlias{APIKeyHash: hashS, Alias: testServiceKey, UpdatedAtMS: syncAliasAt},
	)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	puts := rcv.gotAliasPuts()
	if len(puts) != 1 {
		t.Fatalf("alias snapshots = %d, want 1", len(puts))
	}
	if want := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}}; !reflect.DeepEqual(puts[0].Aliases, want) {
		t.Fatalf("aliases = %+v, want %+v", puts[0].Aliases, want)
	}
	body := string(rcv.gotRequests()[len(rcv.gotRequests())-1].body)
	for _, secret := range []string{syncManagementKey, testServiceKey, sha256Hex(syncManagementKey), sha256Hex(testServiceKey)} {
		if strings.Contains(body, secret) {
			t.Fatalf("the alias snapshot carries a secret or its hash: %s", body)
		}
	}
	if got := loadStatus(t, st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 3 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 3 filtered", got)
	}
}

// TestRunOnceFiltersTheAdminKey pastes a custom admin key, plain text that no
// token rule catches, as an alias: it is checked against the stored admin
// credential and never reaches the receiver. The match gives the key away in
// plaintext, so an alias that merely contains it is filtered too.
func TestRunOnceFiltersTheAdminKey(t *testing.T) {
	const adminKey = "open sesame please"
	credential, err := security.NewAdminCredential(adminKey, "env")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	rcv := newFakeReceiver(t)
	svc, st, source, _ := newAliasSyncService(t, rcv, nil)
	source.admin = &credential
	hashAdmin := sha256Hex("key-admin")
	source.rows = append(aliasSyncRows(),
		appmodel.APIKeyAlias{APIKeyHash: hashAdmin, Alias: " " + adminKey + " ", UpdatedAtMS: syncAliasAt},
		appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-near"), Alias: adminKey + "!", UpdatedAtMS: syncAliasAt},
	)

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	puts := rcv.gotAliasPuts()
	if len(puts) != 1 {
		t.Fatalf("alias snapshots = %d, want 1", len(puts))
	}
	if want := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}}; !reflect.DeepEqual(puts[0].Aliases, want) {
		t.Fatalf("aliases = %+v, want only the plain alias %+v", puts[0].Aliases, want)
	}
	if body := string(rcv.gotRequests()[len(rcv.gotRequests())-1].body); strings.Contains(body, adminKey) {
		t.Fatalf("the alias snapshot carries the admin key: %s", body)
	}
	if got := loadStatus(t, st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 3 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 3 filtered", got)
	}
}

// TestRunOnceKeepsARetiredAdminKeyHashUnsent configures the admin key, known
// only by its stored credential, as a client key with an alias, then removes
// it from CPA's client list: the next run still sends neither the alias row
// nor its hash, and the remembered hash never shows in the status.
func TestRunOnceKeepsARetiredAdminKeyHashUnsent(t *testing.T) {
	const adminKey = "open sesame please"
	adminHash := sha256Hex(adminKey)
	credential, err := security.NewAdminCredential(adminKey, "cli")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	rcv := newFakeReceiver(t)
	clock := newFakeClock(runNow)
	st := &stateStore{settings: rcv.settings()}
	source := &fakeAliasSource{
		rows:  append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt}),
		admin: &credential,
	}
	clientKeys := []string{syncRawKey, adminKey}
	keys := func(context.Context) (CPAKeys, error) {
		return CPAKeys{ClientKeys: clientKeys, ManagementKey: syncManagementKey}, nil
	}
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock).WithAliasSync(source, keys)

	for run, configured := range []bool{true, false} {
		if !configured {
			clientKeys = []string{syncRawKey}
		}
		if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
			t.Fatalf("run %d: runOnce: %v", run, err)
		}
		puts := rcv.gotAliasPuts()
		if len(puts) != run+1 {
			t.Fatalf("run %d: alias snapshots = %d, want %d", run, len(puts), run+1)
		}
		if want := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}}; !reflect.DeepEqual(puts[run].Aliases, want) {
			t.Fatalf("run %d: aliases = %+v, want %+v", run, puts[run].Aliases, want)
		}
		if body := string(rcv.gotRequests()[len(rcv.gotRequests())-1].body); strings.Contains(body, adminHash) {
			t.Fatalf("run %d: the alias snapshot carries the admin key's hash: %s", run, body)
		}
	}
	assertRemembersOnly(t, st, adminHash)
	if strings.Contains(string(st.data), adminHash) {
		t.Fatal("the stored state holds the admin key's unsalted hash")
	}
	status, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if data, _ := json.Marshal(status); strings.Contains(string(data), adminHash) {
		t.Fatalf("the status shows the admin key's hash: %s", data)
	}
}

// storedFingerprints returns the admin key fingerprints of the stored state.
func storedFingerprints(t *testing.T, st *stateStore) []string {
	t.Helper()
	var state storedState
	if err := json.Unmarshal(st.data, &state); err != nil {
		t.Fatalf("decoding the stored state: %v", err)
	}
	return state.AdminKeyFingerprints
}

// assertRemembersOnly fails unless the stored state holds exactly one admin
// key fingerprint, made for hash.
func assertRemembersOnly(t *testing.T, st *stateStore, hash string) {
	t.Helper()
	if got := storedFingerprints(t, st); len(got) != 1 || !parseFingerprints(got).matches(hash) {
		t.Fatalf("stored fingerprints = %v, want one that remembers the admin key's hash", got)
	}
}

// adminKeyScenario is a service whose admin key, known only by its stored
// credential, the test configures as a client key, gives alias rows, and
// retires between runs.
type adminKeyScenario struct {
	adminKey   string
	adminHash  string
	rcv        *fakeReceiver
	st         *stateStore
	source     *fakeAliasSource
	svc        *Service
	clientKeys []string
}

func newAdminKeyScenario(t *testing.T, previous []byte) *adminKeyScenario {
	t.Helper()
	const adminKey = "open sesame please"
	credential, err := security.NewAdminCredential(adminKey, "cli")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	sc := &adminKeyScenario{adminKey: adminKey, adminHash: sha256Hex(adminKey), rcv: newFakeReceiver(t)}
	sc.st = &stateStore{data: previous, settings: sc.rcv.settings()}
	sc.source = &fakeAliasSource{rows: aliasSyncRows(), admin: &credential}
	sc.clientKeys = []string{syncRawKey}
	keys := func(context.Context) (CPAKeys, error) {
		return CPAKeys{ClientKeys: sc.clientKeys, ManagementKey: syncManagementKey}, nil
	}
	sc.svc = newTestService(sc.st, hourlyStub(windowStart, idleHours), sc.rcv, newFakeClock(runNow)).WithAliasSync(sc.source, keys)
	return sc
}

// run performs one run and returns its alias snapshot's request body, failing
// the test when the run sent no alias snapshot, or one that carries the admin
// key or its hash.
func (sc *adminKeyScenario) run(t *testing.T, name string) string {
	t.Helper()
	before := len(sc.rcv.gotAliasPuts())
	_ = sc.svc.runOnce(context.Background(), sc.rcv.settings(), TriggerSchedule, nil)
	if got := len(sc.rcv.gotAliasPuts()); got != before+1 {
		t.Fatalf("%s: alias snapshots = %d, want %d", name, got, before+1)
	}
	requests := sc.rcv.gotRequests()
	last := requests[len(requests)-1]
	if last.method != http.MethodPut || last.path != aliasPath {
		t.Fatalf("%s: last request = %s %s, want the alias snapshot", name, last.method, last.path)
	}
	body := string(last.body)
	if strings.Contains(body, sc.adminKey) || strings.Contains(body, sc.adminHash) {
		t.Fatalf("%s: the alias snapshot carries the admin key or its hash: %s", name, body)
	}
	return body
}

// TestRunOnceFiltersAnAliasContainingTheAdminKeyAfterTheExactOneIsGone names
// one key exactly the admin key and another key an alias that contains it,
// then renames the first: the second alias stays filtered, as the admin key
// is found inside it.
func TestRunOnceFiltersAnAliasContainingTheAdminKeyAfterTheExactOneIsGone(t *testing.T) {
	sc := newAdminKeyScenario(t, nil)
	exact := appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-exact"), Alias: sc.adminKey, UpdatedAtMS: syncAliasAt}
	near := appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-near"), Alias: "prod " + sc.adminKey + " key", UpdatedAtMS: syncAliasAt}
	sc.source.rows = append(aliasSyncRows(), exact, near)
	sc.run(t, "with the exact alias")

	exact.Alias = "Renamed"
	sc.source.rows = append(aliasSyncRows(), exact, near)
	sc.run(t, "after the rename")
	puts := sc.rcv.gotAliasPuts()
	want := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}, {KeyHash: exact.APIKeyHash, Alias: "Renamed", UpdatedAtMs: syncAliasAt}}
	slices.SortFunc(want, func(a, b contractAlias) int { return strings.Compare(a.KeyHash, b.KeyHash) })
	if len(puts) != 2 || !reflect.DeepEqual(puts[1].Aliases, want) {
		t.Fatalf("second snapshot aliases = %+v, want %+v", puts[len(puts)-1].Aliases, want)
	}
}

// TestRunOnceKeepsAnAdminKeyHashUnsentForAnAliasCreatedLater configures the
// admin key as a client key without an alias, then gives it an alias and
// removes it from CPA's client list before the next run: its hash stays
// unsent.
func TestRunOnceKeepsAnAdminKeyHashUnsentForAnAliasCreatedLater(t *testing.T) {
	sc := newAdminKeyScenario(t, nil)
	sc.clientKeys = []string{syncRawKey, sc.adminKey}
	sc.run(t, "configured without an alias")
	assertRemembersOnly(t, sc.st, sc.adminHash)

	sc.clientKeys = []string{syncRawKey}
	sc.source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sc.adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt})
	sc.run(t, "retired with an alias")
	if got := loadStatus(t, sc.st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 2 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 2 filtered", got)
	}
}

// TestRunOnceStoresAnAdminKeyFingerprintWhoseWriteFailed fails the alias
// sync's own write of a new fingerprint: the run's status write stores it.
// When that write fails too, the fingerprint stays pending in memory, the
// next run still keeps the retired key's hash unsent, and stores it.
func TestRunOnceStoresAnAdminKeyFingerprintWhoseWriteFailed(t *testing.T) {
	adminRow := func(sc *adminKeyScenario) []appmodel.APIKeyAlias {
		return append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sc.adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt})
	}
	diskFull := errors.New("disk full")

	t.Run("the status write stores it", func(t *testing.T) {
		sc := newAdminKeyScenario(t, nil)
		sc.clientKeys = []string{syncRawKey, sc.adminKey}
		sc.source.rows = adminRow(sc)
		// Only the alias sync's write has no last run yet.
		sc.st.onSave = func(data []byte) {
			sc.st.saveErr = nil
			if strings.Contains(string(data), `"last_run":null`) {
				sc.st.saveErr = diskFull
			}
		}
		sc.run(t, "the alias sync's write fails")
		assertRemembersOnly(t, sc.st, sc.adminHash)
		if len(sc.svc.pendingAdminKeys) != 0 {
			t.Fatalf("pending fingerprints = %v after a stored status, want none", sc.svc.pendingAdminKeys)
		}
	})

	t.Run("every write fails", func(t *testing.T) {
		sc := newAdminKeyScenario(t, nil)
		sc.clientKeys = []string{syncRawKey, sc.adminKey}
		sc.source.rows = adminRow(sc)
		sc.st.saveErr = diskFull
		sc.run(t, "every write fails")
		if len(sc.st.data) != 0 {
			t.Fatalf("stored state = %s, want nothing stored", sc.st.data)
		}

		sc.st.saveErr = nil
		sc.clientKeys = []string{syncRawKey}
		sc.run(t, "retired")
		assertRemembersOnly(t, sc.st, sc.adminHash)
	})
}

// TestRunOnceKeepsTheAdminKeyFingerprintsOfADamagedStatus stores a status
// with an unreadable field, or an unreadable fingerprint entry, next to a
// remembered fingerprint: the retired key's hash stays unsent and the run's
// status write keeps the fingerprint. Damage confined to the fingerprints
// keeps the usage fields.
func TestRunOnceKeepsTheAdminKeyFingerprintsOfADamagedStatus(t *testing.T) {
	remembered := newAdminKeyFingerprint(sha256Hex("open sesame please"))
	for name, tc := range map[string]struct {
		previous  []byte
		lastError string
	}{
		"another field": {previous: []byte(`{"last_finished_at":"not a time","admin_key_fingerprints":["` + remembered + `"]}`)},
		"another entry": {previous: []byte(`{"last_finished_at":"not a time","admin_key_fingerprints":[5,"` + remembered + `",null,"",{"a":1}]}`)},
		"only an entry": {previous: []byte(`{"last_error":"boom","admin_key_fingerprints":["` + remembered + `",true]}`), lastError: "boom"},
	} {
		t.Run(name, func(t *testing.T) {
			previous := tc.previous
			if state, err := loadState(context.Background(), &stateStore{data: previous}); err != nil || !slices.Equal(state.AdminKeyFingerprints, []string{remembered}) || state.LastFinishedAt != nil || state.LastError != tc.lastError {
				t.Fatalf("loadState = %+v, %v; want the fingerprints and last_error %q kept", state, err, tc.lastError)
			}

			sc := newAdminKeyScenario(t, previous)
			sc.source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sc.adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt})
			sc.run(t, "after the damage")
			if got := storedFingerprints(t, sc.st); !slices.Equal(got, []string{remembered}) {
				t.Fatalf("stored fingerprints = %v, want the remembered one kept", got)
			}
			if got := loadStatus(t, sc.st); got.LastRun == nil {
				t.Fatal("the run's status was not written over the damaged one")
			}
		})
	}
}

// TestRunOnceFiltersAnAliasContainingAFormerAdminKey gives another key an
// alias that contains the admin key, then resets the admin key to a different
// one: the alias stays filtered, as the remembered key is found inside it.
func TestRunOnceFiltersAnAliasContainingAFormerAdminKey(t *testing.T) {
	sc := newAdminKeyScenario(t, nil)
	sc.source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-near"), Alias: "prod " + sc.adminKey + " key", UpdatedAtMS: syncAliasAt})
	sc.run(t, "with the admin key")
	assertRemembersOnly(t, sc.st, sc.adminHash)

	reset, err := security.NewAdminCredential("a different admin key", "cli")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	sc.source.admin = &reset
	sc.run(t, "after a reset to another key")
	if got := loadStatus(t, sc.st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 2 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 2 filtered", got)
	}
	assertRemembersOnly(t, sc.st, sc.adminHash)
}

// TestRunOnceRemembersTheAdminKeyVerifiedBeforeACancellation gives the admin
// key through the configuration and cancels the run while the alias sync
// searches the aliases for a key remembered earlier: the configured key is
// still remembered, so its hash stays unsent after a restart without it.
func TestRunOnceRemembersTheAdminKeyVerifiedBeforeACancellation(t *testing.T) {
	former := newAdminKeyFingerprint(sha256Hex("an older admin key"))
	sc := newAdminKeyScenario(t, []byte(`{"admin_key_fingerprints":["`+former+`"]}`))
	sc.svc.WithAdminKey(sc.adminKey)
	sc.source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sc.adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	keys := sc.svc.clientKeys
	sc.svc.WithAliasSync(sc.source, func(ctx context.Context) (CPAKeys, error) {
		defer cancel()
		return keys(ctx)
	})

	_ = sc.svc.runOnce(ctx, sc.rcv.settings(), TriggerSchedule, nil)
	if puts := sc.rcv.gotAliasPuts(); len(puts) != 0 {
		t.Fatalf("alias snapshots = %d after the cancellation, want none", len(puts))
	}
	if got := storedFingerprints(t, sc.st); len(got) != 2 || !slices.Contains(got, former) || !parseFingerprints(got).matches(sc.adminHash) {
		t.Fatalf("stored fingerprints = %v, want the former one and one for the configured admin key", got)
	}

	sc.svc.WithAliasSync(sc.source, keys).WithAdminKey("")
	sc.run(t, "restarted without the configured key")
	if got := loadStatus(t, sc.st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 2 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 2 filtered", got)
	}
}

// TestRunOnceFiltersAnAliasContainingTheConfiguredAdminKey gives the service
// the admin key of the configuration: an alias that contains it is filtered
// too, and the key's hash is not sent although it is a client key as well.
func TestRunOnceFiltersAnAliasContainingTheConfiguredAdminKey(t *testing.T) {
	const adminKey = "open sesame please"
	rcv := newFakeReceiver(t)
	clock := newFakeClock(runNow)
	st := &stateStore{settings: rcv.settings()}
	source := &fakeAliasSource{rows: append(aliasSyncRows(),
		appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-near"), Alias: adminKey + "!", UpdatedAtMS: syncAliasAt},
	)}
	keys, _ := fakeClientKeys([]string{syncRawKey, adminKey}, nil)
	svc := newTestService(st, hourlyStub(windowStart, idleHours), rcv, clock).WithAliasSync(source, keys).WithAdminKey(" " + adminKey + " ")

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	puts := rcv.gotAliasPuts()
	if len(puts) != 1 {
		t.Fatalf("alias snapshots = %d, want 1", len(puts))
	}
	if want := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}}; !reflect.DeepEqual(puts[0].Aliases, want) {
		t.Fatalf("aliases = %+v, want %+v", puts[0].Aliases, want)
	}
	body := string(rcv.gotRequests()[len(rcv.gotRequests())-1].body)
	if strings.Contains(body, adminKey) || strings.Contains(body, sha256Hex(adminKey)) {
		t.Fatalf("the alias snapshot carries the admin key or its hash: %s", body)
	}
	if got := loadStatus(t, st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 2 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 2 filtered", got)
	}
}

// TestRunOnceAliasRetriesDoNotMoveLastSuccess holds the alias PUT for five
// minutes: last_success_at stays at the end of the usage uploads, and only
// last_finished_at includes the alias step.
func TestRunOnceAliasRetriesDoNotMoveLastSuccess(t *testing.T) {
	rcv := newFakeReceiver(t)
	svc, st, _, clock := newAliasSyncService(t, rcv, nil)
	var putAt time.Time
	rcv.onAlias = func(*http.Request) {
		putAt = clock.lastReading()
		clock.set(putAt.Add(5 * time.Minute))
	}

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	state := loadStatus(t, st)
	if state.LastSuccessAt == nil || state.LastFinishedAt == nil || putAt.IsZero() {
		t.Fatalf("status = %+v, alias PUT at %s", state, putAt)
	}
	if !state.LastSuccessAt.Before(putAt) {
		t.Fatalf("last_success_at = %s, want before the alias PUT at %s", state.LastSuccessAt, putAt)
	}
	if !state.LastFinishedAt.After(putAt.Add(5 * time.Minute)) {
		t.Fatalf("last_finished_at = %s, want after the alias step ended at %s", state.LastFinishedAt, putAt.Add(5*time.Minute))
	}
}

// TestRunOnceAliasRetriesDoNotLoseASentBackfill runs a manual run that sends
// the last pending hour of a backfill while the receiver still accepts it,
// then holds the alias PUT until that hour is older than the receiver
// accepts: the backfill counts as sent, and the log does not call it lost.
func TestRunOnceAliasRetriesDoNotLoseASentBackfill(t *testing.T) {
	logs := captureLogs(t)
	// A clock that stands still unless the alias PUT moves it: reading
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
	pending, _ := json.Marshal(storedState{BackfillFrom: bucketRef(from), BackfillUntil: bucketRef(from.Add(time.Hour))})
	st := &stateStore{data: pending, settings: rcv.settings()}
	keyHash := sha256Hex("sk-aged")
	analytics := analyticsFunc(func(_ context.Context, req monitoring.Request) (monitoring.Response, error) {
		if time.UnixMilli(req.FromMS).UTC().Equal(from) {
			return monitoring.Response{APIKeyStats: statRows(keyHash, model("m", 1, 0.01))}, nil
		}
		return monitoring.Response{}, nil
	})
	keys, _ := fakeClientKeys([]string{syncRawKey}, nil)
	svc := newTestService(st, analytics, rcv, newFakeClock(runNow)).WithAliasSync(&fakeAliasSource{rows: aliasSyncRows()}, keys)
	svc.now = now
	rcv.onAlias = func(*http.Request) {
		mu.Lock()
		current = floorToHour(runNow).Add(time.Hour + time.Minute)
		mu.Unlock()
	}

	if err := svc.runOnce(context.Background(), rcv.settings(), TriggerManual, &from); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	sent := false
	for _, upload := range rcv.gotUploads() {
		for _, bucket := range upload.Buckets {
			sent = sent || bucket.Bucket == formatBucket(from)
		}
	}
	if !sent {
		t.Fatalf("the pending hour %s was not uploaded", formatBucket(from))
	}
	state := loadStatus(t, st)
	if state.AliasSync == nil || state.AliasSync.Outcome != AliasOutcomeOK {
		t.Fatalf("alias_sync = %+v, want ok", state.AliasSync)
	}
	if state.BackfillFrom != nil || state.BackfillUntil != nil || state.BackfillExpired {
		t.Fatalf("the backfill was not completed: %+v", state)
	}
	if strings.Contains(logs.String(), "the hours are lost") {
		t.Fatalf("the log calls the sent backfill lost: %q", logs.String())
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
		adminErr  error
		keysErr   error
		wantCode  string
		wantKeys  int
		wantReads int
	}{
		{name: "client keys unavailable", keysErr: errors.New("read CPA client keys: " + syncRawKey), wantCode: "client_keys_unavailable", wantKeys: 1, wantReads: 1},
		{name: "aliases unavailable", aliasErr: errors.New("database is locked"), wantCode: "aliases_unavailable", wantKeys: 0, wantReads: 1},
		{name: "admin credential unavailable", adminErr: errors.New("database is locked"), wantCode: "aliases_unavailable", wantKeys: 0, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			clock := newFakeClock(runNow)
			st := &stateStore{settings: rcv.settings()}
			source := &fakeAliasSource{rows: aliasSyncRows(), err: tc.aliasErr, adminErr: tc.adminErr}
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

// TestRunOnceMalformedCursorGatesTheAliasSync answers the state request with
// a latestBucket text that is not an hour. A scheduled run refuses it, so the
// receiver is unverified and gets no aliases; a manual run with a start hour
// accepts it, sends its hours and syncs the aliases too.
func TestRunOnceMalformedCursorGatesTheAliasSync(t *testing.T) {
	from := floorToHour(runNow).Add(-2 * time.Hour)
	for _, tc := range []struct {
		name      string
		trigger   string
		from      *time.Time
		wantPuts  int
		wantReads int
	}{
		{name: "scheduled", trigger: TriggerSchedule, wantPuts: 0, wantReads: 0},
		{name: "manual with a start hour", trigger: TriggerManual, from: &from, wantPuts: 1, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			rcv.setLatest("2026-03-10T11:30:00Z")
			previousAlias := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
			previousAlias.ReceiverBaseURL = rcv.srv.URL
			svc, st, source, _ := newAliasSyncService(t, rcv, seededAliasState(t, previousAlias))

			err := svc.runOnce(context.Background(), rcv.settings(), tc.trigger, tc.from)
			if tc.from == nil && !errors.Is(err, ErrMalformedLatestBucket) {
				t.Fatalf("err = %v, want ErrMalformedLatestBucket", err)
			}
			if tc.from != nil && err != nil {
				t.Fatalf("runOnce = %v, want nil", err)
			}
			if got := len(rcv.gotAliasPuts()); got != tc.wantPuts {
				t.Fatalf("alias PUTs = %d, want %d", got, tc.wantPuts)
			}
			if source.reads() != tc.wantReads {
				t.Fatalf("alias table reads = %d, want %d", source.reads(), tc.wantReads)
			}
			state := loadStatus(t, st)
			if tc.wantPuts == 0 {
				if !reflect.DeepEqual(state.AliasSync, previousAlias) {
					t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previousAlias)
				}
				if !strings.Contains(logs.String(), "alias sync: not run, the receiver did not answer the state request") {
					t.Fatalf("missing not-run log line: %q", logs.String())
				}
			} else if state.AliasSync == nil || state.AliasSync.Outcome != AliasOutcomeOK {
				t.Fatalf("alias_sync = %+v, want ok", state.AliasSync)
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
		{name: "admin credential read", setup: func(_ *Service, source *fakeAliasSource, cancel context.CancelFunc) *int {
			source.onLoad = cancel
			source.adminErr = errors.New("context canceled")
			return nil
		}},
		{name: "client keys read", setup: func(svc *Service, source *fakeAliasSource, cancel context.CancelFunc) *int {
			calls := 0
			svc.WithAliasSync(source, func(ctx context.Context) (CPAKeys, error) {
				calls++
				cancel()
				return CPAKeys{}, ctx.Err()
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

// TestRunOnceKeepsAnAdminKeyHashUnsentAfterAResetToTheSameKey remembers the
// admin key as a configured client key with an alias, then resets the admin
// key to the same key (a new salt) and removes it from CPA's client list: its
// hash stays unsent, and no second fingerprint is stored for it.
func TestRunOnceKeepsAnAdminKeyHashUnsentAfterAResetToTheSameKey(t *testing.T) {
	sc := newAdminKeyScenario(t, nil)
	sc.clientKeys = []string{syncRawKey, sc.adminKey}
	sc.source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sc.adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt})
	sc.run(t, "configured")
	sc.run(t, "configured again")
	assertRemembersOnly(t, sc.st, sc.adminHash)

	reset, err := security.NewAdminCredential(sc.adminKey, "cli")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	sc.source.admin = &reset
	sc.clientKeys = []string{syncRawKey}
	sc.run(t, "reset to the same key and retired")
	if got := loadStatus(t, sc.st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 2 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 2 filtered", got)
	}
	assertRemembersOnly(t, sc.st, sc.adminHash)
}

// TestRunOnceRemembersTheConfiguredAdminKey gives the admin key only through
// the configuration, with a plain alias row of its hash, then runs without
// it, as after a restart without CPA_MANAGER_ADMIN_KEY: the hash stays
// unsent.
func TestRunOnceRemembersTheConfiguredAdminKey(t *testing.T) {
	sc := newAdminKeyScenario(t, nil)
	sc.svc.WithAdminKey(sc.adminKey)
	sc.source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sc.adminHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt})
	sc.run(t, "configured")
	assertRemembersOnly(t, sc.st, sc.adminHash)

	sc.svc.WithAdminKey("")
	sc.run(t, "no longer configured")
	if got := loadStatus(t, sc.st).AliasSync; got == nil || got.Sent != 1 || got.Filtered != 2 {
		t.Fatalf("alias_sync = %+v, want 1 sent and 2 filtered", got)
	}
}

// testProtector returns a data key protector for the sealed fingerprints.
func testProtector(t *testing.T) *security.Protector {
	t.Helper()
	protector, err := security.NewProtector([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}
	return protector
}

// assertSealedOnly fails unless the stored state holds exactly one admin key
// fingerprint, sealed with protector and made for hash, and returns it.
func assertSealedOnly(t *testing.T, st *stateStore, protector *security.Protector, hash string) string {
	t.Helper()
	got := storedFingerprints(t, st)
	if len(got) != 1 || !security.IsProtected(got[0]) {
		t.Fatalf("stored fingerprints = %v, want one sealed fingerprint", got)
	}
	opened, err := protector.UnprotectString(got[0])
	if err != nil || !parseFingerprints([]string{opened}).matches(hash) {
		t.Fatalf("the sealed fingerprint opens to %q, %v; want one made for the key's hash", opened, err)
	}
	return got[0]
}

// TestRunOnceSealsTheFingerprintOfALiveSecret makes the Management Key, then
// the service key, the admin key, over a plain fingerprint of it an earlier
// sync stored. Its fingerprint is sealed with the data key, and the plain one
// dropped, with or without an alias row of its hash: a copy of the database
// without the data key cannot test guesses of the live key, also once the
// row is deleted and the admin key reset. Later runs keep the sealed one.
// Without a protector no fingerprint of it is stored.
func TestRunOnceSealsTheFingerprintOfALiveSecret(t *testing.T) {
	for name, secret := range map[string]string{"management key": syncManagementKey, "service key": testServiceKey} {
		t.Run(name, func(t *testing.T) {
			credential, err := security.NewAdminCredential(secret, "cli")
			if err != nil {
				t.Fatalf("NewAdminCredential: %v", err)
			}
			secretHash := sha256Hex(secret)
			plain := newAdminKeyFingerprint(secretHash)
			previous, err := json.Marshal(storedState{AdminKeyFingerprints: []string{plain}})
			if err != nil {
				t.Fatalf("encode state: %v", err)
			}
			rcv := newFakeReceiver(t)
			svc, st, source, _ := newAliasSyncService(t, rcv, previous)
			source.admin = &credential
			near := appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-near"), Alias: "prod " + secret, UpdatedAtMS: syncAliasAt}
			row := appmodel.APIKeyAlias{APIKeyHash: secretHash, Alias: "Shared key", UpdatedAtMS: syncAliasAt}
			run := func(step string, rows ...appmodel.APIKeyAlias) {
				t.Helper()
				source.rows = append(aliasSyncRows(), rows...)
				if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
					t.Fatalf("%s: runOnce: %v", step, err)
				}
				requests := rcv.gotRequests()
				last := requests[len(requests)-1]
				if last.method != http.MethodPut || last.path != aliasPath {
					t.Fatalf("%s: last request = %s %s, want the alias snapshot", step, last.method, last.path)
				}
				if body := string(last.body); strings.Contains(body, secret) || strings.Contains(body, secretHash) {
					t.Fatalf("%s: the alias snapshot carries the key or its hash: %s", step, body)
				}
				if got := loadStatus(t, st).AliasSync; got == nil || got.Sent != 1 {
					t.Fatalf("%s: alias_sync = %+v, want only the plain alias sent", step, got)
				}
				if strings.Contains(string(st.data), plain) {
					t.Fatalf("%s: the stored state keeps the plain fingerprint of the live key", step)
				}
			}

			run("without a protector", near)
			if got := storedFingerprints(t, st); len(got) != 0 {
				t.Fatalf("stored fingerprints = %v, want none of a live key without a protector", got)
			}

			protector := testProtector(t)
			svc.WithProtector(protector)
			st.data = previous
			run("without a row of its hash", near)
			sealed := assertSealedOnly(t, st, protector, secretHash)
			run("with a row of its hash", near, row)
			run("after the row is deleted", near)
			if got := assertSealedOnly(t, st, protector, secretHash); got != sealed {
				t.Fatalf("stored fingerprint = %q, want the sealed one kept: %q", got, sealed)
			}
		})
	}
}

// TestRunOnceKeepsAFormerLiveSecretFiltered makes the Management Key the
// admin key, with an alias of another key that contains it. After a reset of
// the admin key and a move to a CPA with another Management Key, the former
// key, which the previous CPA may still accept, is known only by its sealed
// fingerprint: the alias that contains it stays filtered.
func TestRunOnceKeepsAFormerLiveSecretFiltered(t *testing.T) {
	credential, err := security.NewAdminCredential(syncManagementKey, "cli")
	if err != nil {
		t.Fatalf("NewAdminCredential: %v", err)
	}
	rcv := newFakeReceiver(t)
	svc, st, source, _ := newAliasSyncService(t, rcv, nil)
	svc.WithProtector(testProtector(t))
	source.admin = &credential
	source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-near"), Alias: "prod " + syncManagementKey, UpdatedAtMS: syncAliasAt})
	managementKey := syncManagementKey
	svc.WithAliasSync(source, func(context.Context) (CPAKeys, error) {
		return CPAKeys{ClientKeys: []string{syncRawKey}, ManagementKey: managementKey}, nil
	})
	want := []contractAlias{{KeyHash: syncHashA, Alias: syncAliasText, UpdatedAtMs: syncAliasAt}}
	for _, step := range []string{"while it is the Management Key", "after the reset and the move"} {
		if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
			t.Fatalf("%s: runOnce: %v", step, err)
		}
		puts := rcv.gotAliasPuts()
		if got := puts[len(puts)-1].Aliases; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: aliases = %+v, want %+v", step, got, want)
		}
		requests := rcv.gotRequests()
		if body := string(requests[len(requests)-1].body); strings.Contains(body, syncManagementKey) || strings.Contains(body, sha256Hex(syncManagementKey)) {
			t.Fatalf("%s: the alias snapshot carries the former Management Key or its hash: %s", step, body)
		}
		if got := loadStatus(t, st).AliasSync; got == nil || got.Filtered != 2 {
			t.Fatalf("%s: alias_sync = %+v, want 2 filtered", step, got)
		}

		other, err := security.NewAdminCredential("a new admin key 9", "cli")
		if err != nil {
			t.Fatalf("NewAdminCredential: %v", err)
		}
		source.admin = &other
		managementKey = "another mgmt 7"
	}
}

// TestRunOnceSkipsTheAliasSyncWhenTheSettingsChangeDuringTheRun saves new
// settings while the run reads the aliases, one of which holds the new
// service key. When the receiver, the source or the service key changed, the
// snapshot, filtered with the run's service key, is not sent to the previous
// receiver and the previous alias_sync stays. So does any save during the
// alias sync, as a switch to another receiver that a save during the key
// lookup reverts. A save before the alias sync that keeps all three does not
// stop it.
func TestRunOnceSkipsTheAliasSyncWhenTheSettingsChangeDuringTheRun(t *testing.T) {
	const newKey = "new key 7"
	otherReceiver := func(s *appmodel.UsageExportSettings) {
		s.ReceiverBaseURL, s.ServiceKey, s.Revision = "https://receiver.example", newKey, s.Revision+1
	}
	otherInterval := func(s *appmodel.UsageExportSettings) { s.IntervalMinutes, s.Revision = 60, s.Revision+1 }
	for _, tc := range []struct {
		name string
		// before is saved before the run, change while it reads the
		// aliases; revert saves the run's settings back while it reads the
		// client keys.
		before, change func(*appmodel.UsageExportSettings)
		revert         bool
		sent           bool
	}{
		{name: "another receiver", change: otherReceiver},
		{name: "another service key", change: func(s *appmodel.UsageExportSettings) { s.ServiceKey = newKey }},
		{name: "another source", change: func(s *appmodel.UsageExportSettings) { s.Source = "cpa-other" }},
		{name: "an unreadable service key", change: func(s *appmodel.UsageExportSettings) {
			s.ServiceKey, s.ServiceKeyUnreadable = "", true
		}},
		{name: "another receiver and back", change: otherReceiver, revert: true},
		{name: "another interval", change: otherInterval},
		{name: "another interval before the alias sync", before: otherInterval, sent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rcv := newFakeReceiver(t)
			previousAlias := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
			previousAlias.ReceiverBaseURL = rcv.srv.URL
			svc, st, source, _ := newAliasSyncService(t, rcv, seededAliasState(t, previousAlias))
			source.rows = append(aliasSyncRows(), appmodel.APIKeyAlias{APIKeyHash: sha256Hex("key-new"), Alias: "uses " + newKey, UpdatedAtMS: syncAliasAt})
			if tc.before != nil {
				tc.before(&st.settings)
			}
			if tc.change != nil {
				source.onLoad = func() { tc.change(&st.settings) }
			}
			if tc.revert {
				svc.WithAliasSync(source, func(context.Context) (CPAKeys, error) {
					reverted := rcv.settings()
					reverted.Revision = st.settings.Revision + 1
					st.settings = reverted
					return CPAKeys{ClientKeys: []string{syncRawKey}, ManagementKey: syncManagementKey}, nil
				})
			}

			if err := svc.runOnce(context.Background(), rcv.settings(), TriggerSchedule, nil); err != nil {
				t.Fatalf("runOnce: %v", err)
			}
			puts := rcv.gotAliasPuts()
			if tc.sent {
				if len(puts) != 1 {
					t.Fatalf("alias snapshots = %d, want 1", len(puts))
				}
				return
			}
			if len(puts) != 0 {
				t.Fatalf("alias snapshots = %d, want none after the settings changed", len(puts))
			}
			state := loadStatus(t, st)
			if !reflect.DeepEqual(state.AliasSync, previousAlias) {
				t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previousAlias)
			}
			if state.LastSuccessAt == nil {
				t.Fatalf("the usage status was not recorded: %+v", state)
			}
			if line := "alias sync: the receiver settings changed during the run"; !strings.Contains(logs.String(), line) {
				t.Fatalf("missing log line %q in %q", line, logs.String())
			}
		})
	}
}
