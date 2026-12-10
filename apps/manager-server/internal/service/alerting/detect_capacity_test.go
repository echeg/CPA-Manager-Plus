package alerting

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

var capacityNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// claudePool returns total Claude subscription credentials, the first
// blocked of them quota_blocked with a reset blocked+1 hours from now.
func claudePool(total, blocked int) []CredentialState {
	creds := make([]CredentialState, 0, total)
	for i := 0; i < total; i++ {
		c := CredentialState{Provider: ProviderClaude, AuthIndex: fmt.Sprintf("c%d", i), AuthType: AuthTypeOAuth, Status: "active"}
		if i < blocked {
			c.Status = "error"
			c.QuotaBlocked = true
			c.Unavailable = true
			c.NextRetryAfter = capacityNow.Add(time.Duration(blocked-i+1) * time.Hour)
		}
		creds = append(creds, c)
	}
	return creds
}

// emptyPool is the not-firing condition of a provider without enabled
// subscriptions.
func emptyPool(provider string) Condition {
	return Condition{Key: "capacity:" + provider, Kind: KindCapacity, Severity: SeverityNone, Data: AlertData{Provider: provider}}
}

func TestCapacityConditions(t *testing.T) {
	settings := appmodel.AlertSettings{CapacityThreshold: 1}
	cases := []struct {
		name  string
		creds []CredentialState
		want  []Condition
	}{
		{
			name:  "4 of 7 blocked is above the threshold",
			creds: claudePool(7, 4),
			want: []Condition{{Key: "capacity:claude", Kind: KindCapacity, Severity: SeverityNone,
				Data: AlertData{Provider: ProviderClaude, Available: 3, Total: 7, NextResetAtMS: capacityNow.Add(2 * time.Hour).UnixMilli()}},
				emptyPool(ProviderCodex)},
		},
		{
			name:  "6 of 7 blocked warns",
			creds: claudePool(7, 6),
			want: []Condition{{Key: "capacity:claude", Kind: KindCapacity, Severity: SeverityWarning,
				Data: AlertData{Provider: ProviderClaude, Available: 1, Total: 7, NextResetAtMS: capacityNow.Add(2 * time.Hour).UnixMilli()}},
				emptyPool(ProviderCodex)},
		},
		{
			name:  "7 of 7 blocked is critical",
			creds: claudePool(7, 7),
			want: []Condition{{Key: "capacity:claude", Kind: KindCapacity, Severity: SeverityCritical,
				Data: AlertData{Provider: ProviderClaude, Available: 0, Total: 7, NextResetAtMS: capacityNow.Add(2 * time.Hour).UnixMilli()}},
				emptyPool(ProviderCodex)},
		},
		{
			name:  "no subscriptions gives empty-pool conditions",
			creds: nil,
			want:  []Condition{emptyPool(ProviderClaude), emptyPool(ProviderCodex)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CapacityConditions(capacityNow, settings, tc.creds)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("conditions = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCapacityExcludesDisabledAndNonSubscriptions(t *testing.T) {
	creds := claudePool(3, 1)
	creds = append(creds,
		// Disabled credentials leave M, blocked or not.
		CredentialState{Provider: ProviderClaude, AuthIndex: "d1", AuthType: AuthTypeOAuth, Disabled: true},
		CredentialState{Provider: ProviderClaude, AuthIndex: "d2", AuthType: AuthTypeOAuth, Disabled: true, QuotaBlocked: true,
			NextRetryAfter: capacityNow.Add(10 * time.Minute)},
		// API-key credentials are not subscriptions.
		CredentialState{Provider: ProviderClaude, AuthIndex: "k1", AuthType: AuthTypeAPIKey},
		// Other providers are not watched.
		CredentialState{Provider: "gemini", AuthIndex: "g1", AuthType: AuthTypeOAuth},
	)
	got := CapacityConditions(capacityNow, appmodel.AlertSettings{CapacityThreshold: 1}, creds)
	if len(got) != 2 || got[1] != emptyPool(ProviderCodex) {
		t.Fatalf("conditions = %+v, want a claude condition and an empty codex pool", got)
	}
	if got[0].Data.Total != 3 || got[0].Data.Available != 2 || got[0].Severity != SeverityNone {
		t.Fatalf("condition = %+v, want 2 of 3 not firing", got[0])
	}
	if got[0].Data.NextResetAtMS != capacityNow.Add(2*time.Hour).UnixMilli() {
		t.Fatalf("next reset = %d, the disabled credential's reset must not count", got[0].Data.NextResetAtMS)
	}
}

func TestCapacitySoonestFutureReset(t *testing.T) {
	sub := func(id string, blocked, unavailable bool, retry time.Time) CredentialState {
		return CredentialState{Provider: ProviderCodex, AuthIndex: id, AuthType: AuthTypeOAuth,
			QuotaBlocked: blocked, Unavailable: unavailable, NextRetryAfter: retry}
	}
	creds := []CredentialState{
		sub("x1", true, true, capacityNow.Add(5*time.Hour)),
		sub("x2", false, true, capacityNow.Add(90*time.Minute)), // unavailable alone also blocks
		sub("x3", true, false, capacityNow.Add(-time.Minute)),   // a past retry is not a future reset
		sub("x4", true, true, time.Time{}),                      // unknown retry
	}
	got := CapacityConditions(capacityNow, appmodel.AlertSettings{CapacityThreshold: 1}, creds)
	want := []Condition{emptyPool(ProviderClaude), {Key: "capacity:codex", Kind: KindCapacity, Severity: SeverityCritical,
		Data: AlertData{Provider: ProviderCodex, Available: 0, Total: 4, NextResetAtMS: capacityNow.Add(90 * time.Minute).UnixMilli()}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("conditions = %+v, want %+v", got, want)
	}
}

func TestCapacityBothProvidersAndThreshold(t *testing.T) {
	creds := claudePool(7, 5)
	creds = append(creds,
		CredentialState{Provider: ProviderCodex, AuthIndex: "x1", AuthType: AuthTypeOAuth},
		CredentialState{Provider: ProviderCodex, AuthIndex: "x2", AuthType: AuthTypeOAuth},
	)

	got := CapacityConditions(capacityNow, appmodel.AlertSettings{CapacityThreshold: 2}, creds)
	if len(got) != 2 || got[0].Key != "capacity:claude" || got[1].Key != "capacity:codex" {
		t.Fatalf("conditions = %+v, want claude then codex", got)
	}
	if got[0].Severity != SeverityWarning || got[1].Severity != SeverityWarning {
		t.Fatalf("threshold 2: severities = %q, %q, want warning for 2 available", got[0].Severity, got[1].Severity)
	}

	got = CapacityConditions(capacityNow, appmodel.AlertSettings{CapacityThreshold: 0}, creds)
	if got[0].Severity != SeverityNone || got[1].Severity != SeverityNone {
		t.Fatalf("threshold 0: severities = %q, %q, want none", got[0].Severity, got[1].Severity)
	}
}

func TestCapacityEngineResolveCarriesCounts(t *testing.T) {
	engine := NewEngine(State{})
	settings := appmodel.AlertSettings{CapacityThreshold: 1}

	fired := engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, claudePool(7, 7)))
	if len(fired) != 1 || fired[0].Type != TransitionFired || fired[0].Severity != SeverityCritical {
		t.Fatalf("fired = %+v", fired)
	}
	deesc := engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, claudePool(7, 6)))
	if len(deesc) != 1 || deesc[0].Type != TransitionDeescalated || deesc[0].Data.Available != 1 {
		t.Fatalf("de-escalation = %+v", deesc)
	}
	resolved := engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, claudePool(7, 5)))
	if len(resolved) != 1 || resolved[0].Type != TransitionResolved || resolved[0].Data.Available != 2 || resolved[0].Data.Total != 7 {
		t.Fatalf("resolved = %+v, want 2 of 7", resolved)
	}
	if again := engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, claudePool(7, 5))); len(again) != 0 {
		t.Fatalf("a not-firing pool must stay quiet, got %+v", again)
	}
}

func TestCapacityResolvesWhenThePoolIsEmptied(t *testing.T) {
	engine := NewEngine(State{})
	settings := appmodel.AlertSettings{CapacityThreshold: 1}
	engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, claudePool(7, 7)))

	// Every Claude subscription is disabled: the alert closes without
	// claiming the old "0 of 7" is the new state.
	disabled := claudePool(7, 7)
	for i := range disabled {
		disabled[i].Disabled = true
	}
	resolved := engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, disabled))
	if len(resolved) != 1 || resolved[0].Type != TransitionResolved || resolved[0].Data.Total != 0 {
		t.Fatalf("resolved = %+v, want one resolve with an empty pool", resolved)
	}
	text := RenderTransition(LanguageEN, resolved[0], capacityNow, time.UTC).Text
	if text != "✅ <b>Claude</b>: no enabled subscriptions left in the pool." {
		t.Fatalf("resolve message = %q", text)
	}
	if again := engine.Apply(capacityNow, KindCapacity, CapacityConditions(capacityNow, settings, disabled)); len(again) != 0 {
		t.Fatalf("an empty pool must stay quiet, got %+v", again)
	}
}
