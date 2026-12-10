package alerting

import (
	"log"
	"sort"
	"strings"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// fallbackDetectorName keys the fallback detector state in State.Detectors.
	fallbackDetectorName = "fallback"
	// fallbackTargetAPI is the routing fallback target that sends requests to
	// a paid API-key credential.
	fallbackTargetAPI = "api"
	// routingModeAPI is the routing mode where the API-key credential is the
	// primary route, so its traffic is not a fallback.
	routingModeAPI = "api"
	// claudeModelPrefix marks a Claude request in RequestedModel.
	claudeModelPrefix = "claude-"
	// codexFallbackTarget labels the Claude->Codex fallback leg.
	codexFallbackTarget = "Codex"
)

// fallbackEpisode is one run of fallback traffic for a provider. Every time
// is an event time (usage.Event.TimestampMS), never the consume time.
type fallbackEpisode struct {
	Target       string `json:"target,omitempty"`
	RequestCount int    `json:"request_count"`
	StartedAtMS  int64  `json:"started_at_ms"`
	LastAtMS     int64  `json:"last_at_ms"`
}

// FallbackState is the serialised fallback detector state, keyed by provider.
// It holds the latest episode per provider, open or closed.
type FallbackState struct {
	Episodes map[string]fallbackEpisode `json:"episodes,omitempty"`
}

// FallbackDetector reports traffic served by an API-key fallback credential
// or by the Claude->Codex fallback. It is not safe for concurrent use: the
// service guards it with the detector mutex.
type FallbackDetector struct {
	episodes map[string]*fallbackEpisode
	routing  RoutingState
	// haveRouting is false until the first successful routing poll; API-key
	// events cannot be classified before that.
	haveRouting bool
	// loggedNoRouting keeps the "no routing yet" log line to one per detector.
	loggedNoRouting bool
}

// NewFallbackDetector restores a detector from its persisted state. Routing
// is never persisted: it comes from the next successful poll.
func NewFallbackDetector(state FallbackState) *FallbackDetector {
	d := &FallbackDetector{episodes: make(map[string]*fallbackEpisode, len(state.Episodes))}
	for provider, episode := range state.Episodes {
		provider = strings.ToLower(strings.TrimSpace(provider))
		if provider != ProviderClaude && provider != ProviderCodex {
			continue
		}
		copied := episode
		d.episodes[provider] = &copied
	}
	return d
}

// State returns the detector state for persistence.
func (d *FallbackDetector) State() FallbackState {
	state := FallbackState{Episodes: make(map[string]fallbackEpisode, len(d.episodes))}
	for provider, episode := range d.episodes {
		state.Episodes[provider] = *episode
	}
	return state
}

// SetRouting stores the routing profiles of the latest successful poll.
func (d *FallbackDetector) SetRouting(routing RoutingState) {
	d.routing = routing
	d.haveRouting = true
}

// Reset drops the episodes and the routing, for example when the CPA base URL
// changes.
func (d *FallbackDetector) Reset() {
	d.episodes = make(map[string]*fallbackEpisode)
	d.routing = RoutingState{}
	d.haveRouting = false
	d.loggedNoRouting = false
}

// Observe feeds usage events in consumed order and reports whether a new
// episode opened, so the service can evaluate without waiting for the next
// tick. A matching event joins the provider's open episode; with no open
// episode it opens a new one only if its time is within the quiet window of
// now, so a stale backlog after a restart does not announce an old fallback.
func (d *FallbackDetector) Observe(now time.Time, settings appmodel.AlertSettings, events []usage.Event) bool {
	quietMS := fallbackQuiet(settings).Milliseconds()
	nowMS := now.UnixMilli()
	opened := false
	for i := range events {
		event := &events[i]
		provider, target, ok := d.classify(event)
		if !ok {
			continue
		}
		at := event.TimestampMS
		if at > nowMS {
			at = nowMS // a skewed clock must not keep an episode open
		}
		episode := d.episodes[provider]
		if episode != nil && nowMS-episode.LastAtMS < quietMS {
			episode.RequestCount++
			if at > episode.LastAtMS {
				episode.LastAtMS = at
			}
			if at < episode.StartedAtMS {
				episode.StartedAtMS = at
			}
			if target != "" {
				episode.Target = target
			}
			continue
		}
		if nowMS-at >= quietMS {
			continue
		}
		d.episodes[provider] = &fallbackEpisode{Target: target, RequestCount: 1, StartedAtMS: at, LastAtMS: at}
		opened = true
	}
	return opened
}

// Conditions returns a warning fallback:<provider> condition for every open
// episode. A closed episode yields a SeverityNone condition carrying its
// request count and duration, so the engine resolves a firing key with them.
func (d *FallbackDetector) Conditions(now time.Time, settings appmodel.AlertSettings) []Condition {
	quietMS := fallbackQuiet(settings).Milliseconds()
	nowMS := now.UnixMilli()

	providers := make([]string, 0, len(d.episodes))
	for provider := range d.episodes {
		providers = append(providers, provider)
	}
	sort.Strings(providers)

	conditions := make([]Condition, 0, len(providers))
	for _, provider := range providers {
		episode := d.episodes[provider]
		severity := SeverityWarning
		if nowMS-episode.LastAtMS >= quietMS {
			severity = SeverityNone
		}
		conditions = append(conditions, Condition{
			Key:      KindFallback + ":" + provider,
			Kind:     KindFallback,
			Severity: severity,
			Data: AlertData{
				Provider:     provider,
				Target:       episode.Target,
				RequestCount: episode.RequestCount,
				StartedAtMS:  episode.StartedAtMS,
				LastAtMS:     episode.LastAtMS,
			},
		})
	}
	return conditions
}

// classify returns the episode provider and target label of a fallback event.
//   - Claude->Codex: a codex event whose requested model is a Claude model.
//     It counts under claude and needs no routing data.
//   - API-key fallback: an apikey event on the credential its profile names as
//     api-credential with fallback.target api, outside mode api. The profile is
//     the key profile matching event.APIKeyHash, else the shared one.
func (d *FallbackDetector) classify(event *usage.Event) (string, string, bool) {
	provider := strings.ToLower(strings.TrimSpace(event.Provider))
	if provider == ProviderCodex && strings.HasPrefix(strings.ToLower(strings.TrimSpace(event.RequestedModel)), claudeModelPrefix) {
		return ProviderClaude, codexFallbackTarget, true
	}
	if normalizeAuthType(event.AuthType) != AuthTypeAPIKey {
		return "", "", false
	}
	if provider != ProviderClaude && provider != ProviderCodex {
		return "", "", false
	}
	authIndex := strings.TrimSpace(event.AuthIndex)
	if authIndex == "" {
		return "", "", false
	}
	if !d.haveRouting {
		if !d.loggedNoRouting {
			d.loggedNoRouting = true
			log.Printf("[alerts] ignoring API-key usage events until the first successful routing poll")
		}
		return "", "", false
	}
	routing, ok := d.routing.ProfileForKeyHash(event.APIKeyHash).Providers[provider]
	if !ok || routing.Disabled || routing.Mode == routingModeAPI || routing.FallbackTarget != fallbackTargetAPI {
		return "", "", false
	}
	if routing.APICredential == "" || routing.APICredential != authIndex {
		return "", "", false
	}
	return provider, d.apiCredentialLabel(provider, authIndex, event), true
}

// apiCredentialLabel names the fallback credential: the routing label, else
// the event's label snapshot. An empty label renders as "API key".
func (d *FallbackDetector) apiCredentialLabel(provider string, authIndex string, event *usage.Event) string {
	for _, credential := range d.routing.APICredentials[provider] {
		if credential.AuthIndex == authIndex && credential.Label != "" {
			return credential.Label
		}
	}
	return eventLabel(event)
}

func fallbackQuiet(settings appmodel.AlertSettings) time.Duration {
	minutes := inBounds(settings.FallbackQuietMinutes, minFallbackQuietMinutes, maxFallbackQuietMinutes, defaultFallbackQuietMinutes)
	return time.Duration(minutes) * time.Minute
}
