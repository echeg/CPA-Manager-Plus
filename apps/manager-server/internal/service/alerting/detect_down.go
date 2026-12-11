package alerting

import (
	"sort"
	"strings"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// downDetectorName keys the down detector state in State.Detectors.
	downDetectorName = "down"
	// downMinFailures is how many counted failures in a row a credential
	// needs before it can be reported down.
	downMinFailures = 3
)

// downCredential is the per-credential down state. Every time is an event
// time (usage.Event.TimestampMS), never the time the event was consumed.
type downCredential struct {
	Provider         string `json:"provider"`
	Label            string `json:"label,omitempty"`
	Failures         int    `json:"failures,omitempty"`
	FirstFailureAtMS int64  `json:"first_failure_at_ms,omitempty"`
	LastStatusCode   int    `json:"last_status_code,omitempty"`
	LastFailSummary  string `json:"last_fail_summary,omitempty"`
	LastSuccessAtMS  int64  `json:"last_success_at_ms,omitempty"`
	NewestEventAtMS  int64  `json:"newest_event_at_ms,omitempty"`
	// AuthFailedSinceMS is the time of the first successful poll that showed
	// the credential out of rotation for an auth failure
	// (CredentialState.AuthFailure); zero once a poll no longer shows it.
	// Only polls set and clear it, never events.
	AuthFailedSinceMS int64  `json:"auth_failed_since_ms,omitempty"`
	AuthFailure       string `json:"auth_failure,omitempty"`
}

// wasDown reports whether the credential may have a firing down alert.
func (c *downCredential) wasDown() bool {
	return c.Failures >= downMinFailures || c.AuthFailedSinceMS > 0
}

// DownState is the serialised down detector state, keyed by auth_index.
type DownState struct {
	Credentials map[string]downCredential `json:"credentials,omitempty"`
}

// DownDetector reports subscriptions that keep failing. It is not safe for
// concurrent use: the service guards it with the detector mutex.
type DownDetector struct {
	credentials map[string]*downCredential
	// removed holds the failing credentials the last Prune dropped, until
	// the next Conditions reports them; it is not persisted.
	removed map[string]downCredential
}

// NewDownDetector restores a detector from its persisted state.
func NewDownDetector(state DownState) *DownDetector {
	d := &DownDetector{credentials: make(map[string]*downCredential, len(state.Credentials))}
	for authIndex, entry := range state.Credentials {
		if strings.TrimSpace(authIndex) == "" {
			continue
		}
		copied := entry
		d.credentials[authIndex] = &copied
	}
	return d
}

// State returns the detector state for persistence.
func (d *DownDetector) State() DownState {
	state := DownState{Credentials: make(map[string]downCredential, len(d.credentials))}
	for authIndex, entry := range d.credentials {
		state.Credentials[authIndex] = *entry
	}
	return state
}

// Reset drops all state, for example when the CPA base URL changes.
func (d *DownDetector) Reset() {
	d.credentials = make(map[string]*downCredential)
	d.removed = nil
}

// Observe feeds usage events in consumed order. Only Claude and Codex OAuth
// subscription events are used:
//   - 401, 403, 408, 5xx and status 0 (transport) count as failures;
//   - 429 and other 4xx neither count nor reset;
//   - a non-failed event resets the credential;
//   - an event older than the credential's newest seen event is ignored, so a
//     late success cannot hide newer failures.
//
// A success leaves a poll-reported auth failure alone: only the next poll can
// clear it, so a down alert neither flaps nor resolves on a stale success.
// FailBody is never read.
func (d *DownDetector) Observe(events []usage.Event) {
	for i := range events {
		event := &events[i]
		provider, ok := subscriptionProvider(event)
		if !ok {
			continue
		}
		authIndex := strings.TrimSpace(event.AuthIndex)
		entry := d.credentials[authIndex]
		if entry == nil {
			entry = &downCredential{}
			d.credentials[authIndex] = entry
		}
		at := event.TimestampMS
		if at < entry.NewestEventAtMS {
			continue
		}
		entry.NewestEventAtMS = at
		entry.Provider = provider
		if label := eventLabel(event); label != "" {
			entry.Label = label
		}

		if !event.Failed {
			entry.Failures = 0
			entry.FirstFailureAtMS = 0
			entry.LastStatusCode = 0
			entry.LastFailSummary = ""
			entry.LastSuccessAtMS = at
			continue
		}
		if !countedFailure(event.FailStatusCode) {
			continue
		}
		entry.Failures++
		if entry.Failures == 1 {
			entry.FirstFailureAtMS = at
		}
		entry.LastStatusCode = event.FailStatusCode
		entry.LastFailSummary = truncateRunes(strings.TrimSpace(event.FailSummary), maxFailSummaryRunes)
	}
}

// Prune applies the latest successful poll at now. It records every
// subscription CPA took out of rotation for an auth failure
// (CredentialState.AuthFailure) and clears that mark from the others: with no
// requests routed to such a credential, its usage events alone would never
// reach the failure threshold. It then drops the state of every credential
// the poll no longer lists as an enabled subscription, so its down alert
// resolves; the next Conditions marks that resolve as a removal. A credential
// CPA disabled itself for a ToS suspension stays, as an auth failure. The
// service calls it only after a successful poll.
func (d *DownDetector) Prune(now time.Time, credentials []CredentialState) {
	nowMS := now.UnixMilli()
	listed := make(map[string]bool, len(credentials))
	for _, c := range credentials {
		authIndex := strings.TrimSpace(c.AuthIndex)
		if authIndex == "" || !c.IsSubscription() {
			continue
		}
		status, failed := c.AuthFailure()
		if c.Disabled && !failed {
			continue
		}
		listed[authIndex] = true
		entry := d.credentials[authIndex]
		if !failed {
			if entry != nil {
				entry.AuthFailedSinceMS = 0
				entry.AuthFailure = ""
			}
			continue
		}
		if entry == nil {
			entry = &downCredential{}
			d.credentials[authIndex] = entry
		}
		if entry.Provider == "" {
			entry.Provider = c.Provider
		}
		if entry.Label == "" {
			entry.Label = c.Label
		}
		if entry.AuthFailedSinceMS <= 0 {
			entry.AuthFailedSinceMS = nowMS
		}
		entry.AuthFailure = truncateRunes(status, maxFailSummaryRunes)
	}
	for authIndex, entry := range d.credentials {
		if listed[authIndex] {
			continue
		}
		if entry.wasDown() {
			if d.removed == nil {
				d.removed = make(map[string]downCredential)
			}
			d.removed[authIndex] = *entry
		}
		delete(d.credentials, authIndex)
	}
}

// Conditions returns a critical down:<provider>:<auth_index> condition for
// every credential with at least three counted failures in a row whose first
// failure is at least the configured delay old, with no success since, and
// for every credential polls have shown out of rotation for an auth failure
// for at least the configured delay. It also
// reports, once, a SeverityNone condition marked Removed for every failing
// credential the last Prune dropped, so a firing key resolves as removed
// rather than "answering again".
func (d *DownDetector) Conditions(now time.Time, settings appmodel.AlertSettings) []Condition {
	downAfter := time.Duration(inBounds(settings.DownAfterMinutes, minDownAfterMinutes, maxDownAfterMinutes, defaultDownAfterMinutes)) * time.Minute
	nowMS := now.UnixMilli()

	authIndexes := make([]string, 0, len(d.credentials))
	for authIndex := range d.credentials {
		authIndexes = append(authIndexes, authIndex)
	}
	sort.Strings(authIndexes)

	var conditions []Condition
	removed := make([]string, 0, len(d.removed))
	for authIndex := range d.removed {
		removed = append(removed, authIndex)
	}
	sort.Strings(removed)
	for _, authIndex := range removed {
		entry := d.removed[authIndex]
		conditions = append(conditions, Condition{
			Key:      KindDown + ":" + entry.Provider + ":" + authIndex,
			Kind:     KindDown,
			Severity: SeverityNone,
			Data:     AlertData{Provider: entry.Provider, AuthIndex: authIndex, Label: entry.Label, Removed: true},
		})
	}
	d.removed = nil

	downAfterMS := downAfter.Milliseconds()
	for _, authIndex := range authIndexes {
		entry := d.credentials[authIndex]
		byEvents := entry.Failures >= downMinFailures && entry.FirstFailureAtMS > 0 &&
			nowMS-entry.FirstFailureAtMS >= downAfterMS
		byPoll := entry.AuthFailedSinceMS > 0 && nowMS-entry.AuthFailedSinceMS >= downAfterMS
		if !byEvents && !byPoll {
			continue
		}
		data := AlertData{
			Provider:  entry.Provider,
			AuthIndex: authIndex,
			Label:     entry.Label,
		}
		if entry.Failures > 0 {
			data.FailureCount = entry.Failures
			data.FirstFailureAtMS = entry.FirstFailureAtMS
			data.LastStatusCode = entry.LastStatusCode
			data.LastFailSummary = entry.LastFailSummary
		}
		if entry.AuthFailedSinceMS > 0 {
			data.CPAStatus = entry.AuthFailure
		}
		conditions = append(conditions, Condition{
			Key:      KindDown + ":" + entry.Provider + ":" + authIndex,
			Kind:     KindDown,
			Severity: SeverityCritical,
			Data:     data,
		})
	}
	return conditions
}

// subscriptionProvider returns the normalised provider of a Claude or Codex
// OAuth subscription event with an auth index.
func subscriptionProvider(event *usage.Event) (string, bool) {
	if normalizeAuthType(event.AuthType) != AuthTypeOAuth {
		return "", false
	}
	if strings.TrimSpace(event.AuthIndex) == "" {
		return "", false
	}
	provider := strings.ToLower(strings.TrimSpace(event.Provider))
	if provider != ProviderClaude && provider != ProviderCodex {
		return "", false
	}
	return provider, true
}

// countedFailure reports whether a failed status means the subscription is
// not answering: auth failures, timeouts, server errors and transport errors.
// Rate limits and other client errors say nothing about the subscription.
func countedFailure(status int) bool {
	switch {
	case status == 0, status == 401, status == 403, status == 408:
		return true
	case status >= 500:
		return true
	default:
		return false
	}
}

func eventLabel(event *usage.Event) string {
	if label := strings.TrimSpace(event.AuthLabelSnapshot); label != "" {
		return label
	}
	return strings.TrimSpace(event.AccountSnapshot)
}
