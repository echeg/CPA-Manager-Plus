package usageexport

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

const aliasTestReceiver = "https://receiver.example"

func aliasTestSettings() appmodel.UsageExportSettings {
	return appmodel.UsageExportSettings{
		Enabled:         true,
		ReceiverBaseURL: aliasTestReceiver,
		ServiceKey:      testServiceKey,
		Source:          "cpa-main",
		IntervalMinutes: 5,
	}
}

func aliasStatusFixture(outcome, code string, at time.Time) *AliasSyncStatus {
	return &AliasSyncStatus{
		Outcome:         outcome,
		Code:            code,
		At:              at.UTC(),
		Sent:            3,
		Filtered:        1,
		Stored:          2,
		Removed:         1,
		Rejected:        0,
		ReceiverBaseURL: aliasTestReceiver,
		Source:          "cpa-main",
	}
}

// newAliasStatusService returns a service over st with a fixed clock; it
// sends nothing, since only recordRun and Status are exercised.
func newAliasStatusService(st settingsStore) *Service {
	svc := New(st, nil)
	svc.now = newFakeClock(runNow).now
	return svc
}

func seededAliasState(t *testing.T, alias *AliasSyncStatus) []byte {
	t.Helper()
	data, err := json.Marshal(storedState{AliasSync: alias})
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	return data
}

func TestRecordRunStoresTheAliasSyncStatus(t *testing.T) {
	st := &stateStore{settings: aliasTestSettings()}
	svc := newAliasStatusService(st)
	alias := aliasStatusFixture(AliasOutcomeWarning, string(aliasCodeNotSupported), runNow)

	if err := svc.recordRun(context.Background(), aliasTestSettings(), RunSummary{Trigger: TriggerSchedule}, nil, false, "", nil, runNow, alias); err != nil {
		t.Fatalf("recordRun: %v", err)
	}
	got := loadStatus(t, st).AliasSync
	if got == nil || !reflect.DeepEqual(*got, *alias) {
		t.Fatalf("alias_sync = %+v, want %+v", got, alias)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(st.data, &raw); err != nil {
		t.Fatalf("decode stored blob: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw["alias_sync"], &fields); err != nil {
		t.Fatalf("decode alias_sync: %v", err)
	}
	want := []string{"outcome", "code", "at", "sent", "filtered", "stored", "removed", "rejected", "receiver_base_url", "source"}
	if len(fields) != len(want) {
		t.Fatalf("alias_sync fields = %v, want %v", fields, want)
	}
	for _, name := range want {
		if _, ok := fields[name]; !ok {
			t.Fatalf("alias_sync lacks %q: %v", name, fields)
		}
	}
}

func TestRecordRunWithoutAliasResultKeepsThePreviousOne(t *testing.T) {
	previous := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
	st := &stateStore{data: seededAliasState(t, previous), settings: aliasTestSettings()}
	svc := newAliasStatusService(st)

	if err := svc.recordRun(context.Background(), aliasTestSettings(), RunSummary{Trigger: TriggerSchedule}, nil, true, "receiver down", nil, runNow, nil); err != nil {
		t.Fatalf("recordRun: %v", err)
	}
	state := loadStatus(t, st)
	if state.AliasSync == nil || !reflect.DeepEqual(*state.AliasSync, *previous) {
		t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previous)
	}
	if state.LastError != "receiver down" {
		t.Fatalf("last_error = %q", state.LastError)
	}
}

func TestRecordRunDropsAnAliasResultOfAChangedReceiver(t *testing.T) {
	previous := aliasStatusFixture(AliasOutcomeOK, "", runNow.Add(-time.Hour))
	for _, tc := range []struct {
		name   string
		change func(st *stateStore)
	}{
		{name: "another receiver URL", change: func(st *stateStore) { st.settings.ReceiverBaseURL = "https://other.receiver.example" }},
		{name: "another source", change: func(st *stateStore) { st.settings.Source = "cpa-other" }},
		{name: "a failed settings read", change: func(st *stateStore) { st.settingsErr = errors.New("database is locked") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			st := &stateStore{data: seededAliasState(t, previous), settings: aliasTestSettings()}
			tc.change(st)
			svc := newAliasStatusService(st)
			fresh := aliasStatusFixture(AliasOutcomeStale, "", runNow)

			if err := svc.recordRun(context.Background(), aliasTestSettings(), RunSummary{Trigger: TriggerSchedule}, nil, false, "", nil, runNow, fresh); err != nil {
				t.Fatalf("recordRun: %v", err)
			}
			state := loadStatus(t, st)
			if state.AliasSync == nil || !reflect.DeepEqual(*state.AliasSync, *previous) {
				t.Fatalf("alias_sync = %+v, want the previous %+v", state.AliasSync, previous)
			}
			if state.LastSuccessAt == nil || state.LastError != "" {
				t.Fatalf("the usage run is not recorded as a success: %+v", state)
			}
		})
	}
}

// TestRecordRunAcceptsAnEquivalentReceiverURL covers a stored base URL that
// differs from the result's only in form: it names the same receiver.
func TestRecordRunAcceptsAnEquivalentReceiverURL(t *testing.T) {
	settings := aliasTestSettings()
	settings.ReceiverBaseURL = "  HTTPS://Receiver.Example/  "
	st := &stateStore{settings: settings}
	svc := newAliasStatusService(st)
	alias := aliasStatusFixture(AliasOutcomeOK, "", runNow)

	if err := svc.recordRun(context.Background(), settings, RunSummary{}, nil, false, "", nil, runNow, alias); err != nil {
		t.Fatalf("recordRun: %v", err)
	}
	if got := loadStatus(t, st).AliasSync; got == nil {
		t.Fatalf("alias_sync was dropped for the same receiver")
	}
}

// TestRecordRunAliasResultLeavesUsageFieldsAlone records the same run with and
// without an alias result: every usage field, including the backfill, is the
// same either way.
func TestRecordRunAliasResultLeavesUsageFieldsAlone(t *testing.T) {
	skipped := floorToHour(runNow).Add(-20 * 24 * time.Hour)
	previousSuccess := runNow.Add(-2 * time.Hour).UTC()
	seed, _ := json.Marshal(storedState{
		LastSuccessAt: &previousSuccess,
		BackfillFrom:  bucketRef(skipped),
	})
	for _, failed := range []bool{false, true} {
		record := func(alias *AliasSyncStatus) storedState {
			st := &stateStore{data: seed, settings: aliasTestSettings()}
			svc := newAliasStatusService(st)
			summary := RunSummary{Trigger: TriggerManual, Hours: 3, RowsSent: 7}
			gap := &backfillGap{from: skipped.Add(time.Hour)}
			errText := ""
			if failed {
				errText = "receiver answered 500"
			}
			if err := svc.recordRun(context.Background(), aliasTestSettings(), summary, gap, failed, errText, nil, runNow, alias); err != nil {
				t.Fatalf("recordRun: %v", err)
			}
			return loadStatus(t, st)
		}
		without := record(nil)
		with := record(aliasStatusFixture(AliasOutcomeWarning, "http_500", runNow))
		if with.AliasSync == nil {
			t.Fatalf("failed=%v: alias_sync was not recorded", failed)
		}
		with.AliasSync = nil
		if !reflect.DeepEqual(with, without) {
			t.Fatalf("failed=%v: an alias result changed the usage fields:\nwith    %+v\nwithout %+v", failed, with, without)
		}
	}
}

func TestStatusShowsTheAliasSyncOfTheCurrentReceiverOnly(t *testing.T) {
	stored := aliasStatusFixture(AliasOutcomeOK, "", runNow)
	for _, tc := range []struct {
		name    string
		change  func(st *stateStore)
		visible bool
	}{
		{name: "same receiver and source", change: func(*stateStore) {}, visible: true},
		{name: "same receiver in another form", change: func(st *stateStore) { st.settings.ReceiverBaseURL = "https://RECEIVER.example/" }, visible: true},
		{name: "another receiver URL", change: func(st *stateStore) { st.settings.ReceiverBaseURL = "https://other.receiver.example" }},
		{name: "another source", change: func(st *stateStore) { st.settings.Source = "cpa-other" }},
		{name: "no receiver configured", change: func(st *stateStore) { st.settings = appmodel.UsageExportSettings{} }},
		{name: "a failed settings read", change: func(st *stateStore) { st.settingsErr = errors.New("database is locked") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &stateStore{data: seededAliasState(t, stored), settings: aliasTestSettings()}
			tc.change(st)
			svc := newAliasStatusService(st)

			status, err := svc.Status(context.Background())
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if tc.visible {
				if status.AliasSync == nil || !reflect.DeepEqual(*status.AliasSync, *stored) {
					t.Fatalf("alias_sync = %+v, want %+v", status.AliasSync, stored)
				}
				return
			}
			if status.AliasSync != nil {
				t.Fatalf("alias_sync of another receiver is shown: %+v", status.AliasSync)
			}
			data, err := json.Marshal(status)
			if err != nil {
				t.Fatalf("encode status: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatalf("decode status: %v", err)
			}
			if got := string(fields["alias_sync"]); got != "null" {
				t.Fatalf("status alias_sync = %s, want null", got)
			}
		})
	}
}

func TestStatusWithoutAliasSyncIgnoresAFailedSettingsRead(t *testing.T) {
	st := &stateStore{settingsErr: errors.New("database is locked")}
	svc := newAliasStatusService(st)
	status, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.AliasSync != nil {
		t.Fatalf("alias_sync = %+v, want nil", status.AliasSync)
	}
}
