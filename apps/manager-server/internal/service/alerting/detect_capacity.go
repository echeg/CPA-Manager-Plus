package alerting

import (
	"strings"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// capacityProviders are the providers whose subscription pool is watched, in
// the order their conditions are returned.
var capacityProviders = []string{ProviderClaude, ProviderCodex}

// CapacityConditions reports the subscription pool of each provider from the
// latest successful poll. Per provider, over the enabled subscription
// credentials (M of them), a credential is available when it is neither
// quota_blocked nor unavailable (N of them):
//   - M == 0: a SeverityNone condition with Total 0, so a firing key
//     resolves with "no enabled subscriptions left" instead of its stale
//     counts;
//   - N == 0: critical;
//   - N <= threshold: warning;
//   - otherwise a SeverityNone condition that carries N and M, so the resolve
//     message of a firing key reads "2 of 7 available".
//
// NextResetAtMS is the soonest next_retry_after after now among the blocked
// credentials, or zero when none is known.
func CapacityConditions(now time.Time, settings appmodel.AlertSettings, credentials []CredentialState) []Condition {
	threshold := inBounds(settings.CapacityThreshold, minCapacityThreshold, maxCapacityThreshold, defaultCapacityThreshold)

	type pool struct {
		total, available int
		nextReset        time.Time
	}
	pools := make(map[string]*pool, len(capacityProviders))
	for _, c := range credentials {
		if !c.IsSubscription() || c.Disabled {
			continue
		}
		p := pools[c.Provider]
		if p == nil {
			p = &pool{}
			pools[c.Provider] = p
		}
		p.total++
		if !c.QuotaBlocked && !c.Unavailable {
			p.available++
			continue
		}
		if c.NextRetryAfter.After(now) && (p.nextReset.IsZero() || c.NextRetryAfter.Before(p.nextReset)) {
			p.nextReset = c.NextRetryAfter
		}
	}

	conditions := make([]Condition, 0, len(capacityProviders))
	for _, provider := range capacityProviders {
		p := pools[provider]
		if p == nil {
			p = &pool{}
		}
		severity := SeverityNone
		switch {
		case p.total == 0:
		case p.available == 0:
			severity = SeverityCritical
		case p.available <= threshold:
			severity = SeverityWarning
		}
		data := AlertData{Provider: provider, Available: p.available, Total: p.total}
		if !p.nextReset.IsZero() {
			data.NextResetAtMS = p.nextReset.UnixMilli()
		}
		conditions = append(conditions, Condition{
			Key:      capacityKey(provider),
			Kind:     KindCapacity,
			Severity: severity,
			Data:     data,
		})
	}
	return conditions
}

func capacityKey(provider string) string {
	return KindCapacity + ":" + strings.ToLower(strings.TrimSpace(provider))
}
