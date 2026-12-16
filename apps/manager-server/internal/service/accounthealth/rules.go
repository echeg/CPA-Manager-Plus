// Package accounthealth decides whether an account misbehaves on a model
// compared with other accounts of the same kind, from recent usage events.
package accounthealth

import (
	"sort"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

const (
	Window                   = time.Hour
	MinPeerRequests          = 5
	MinFailures              = 3
	MinFailureRate           = 0.20
	MinFailureRateAbovePeers = 0.15
	MinTTFTSamples           = 3
	SlowTTFTRatio            = 2.0
	MinSlowTTFTGapMS         = 2000
	MaxErrorCodes            = 3

	VerdictOK      = "ok"
	VerdictSlow    = "slow"
	VerdictFailing = "failing"
)

// Event is one usage event reduced to the fields health rules need.
type Event struct {
	AuthIndex, Provider, AuthType string
	Model, RequestedModel         string
	Failed                        bool
	StatusCode                    int
	HeaderErrorCode, FailBody     string
	TTFTMS                        int64
}

type ErrorCode struct {
	Code    string `json:"code"`
	Count   int    `json:"count"`
	Counted bool   `json:"counted"`
}

type ModelHealth struct {
	Model                 string      `json:"model"`
	Requests              int         `json:"requests"`
	Failures              int         `json:"failures"`
	FailureRate           float64     `json:"failure_rate"`
	MedianTTFTMS          int64       `json:"median_ttft_ms"`
	TTFTSamples           int         `json:"ttft_samples"`
	PeerCount             int         `json:"peer_count"`
	PeerMedianFailureRate float64     `json:"peer_median_failure_rate"`
	PeerMedianTTFTMS      int64       `json:"peer_median_ttft_ms"`
	Verdict               string      `json:"verdict"`
	ErrorCodes            []ErrorCode `json:"error_codes"`
}

type Account struct {
	AuthIndex    string        `json:"auth_index"`
	Provider     string        `json:"provider"`
	AuthType     string        `json:"auth_type"`
	Verdict      string        `json:"verdict"`
	VerdictModel string        `json:"verdict_model,omitempty"`
	Models       []ModelHealth `json:"models"`
}

type unitKey struct{ authIndex, model string }

type unit struct {
	provider, authType string
	health             ModelHealth
	ttfts              []int64
	codes              map[ErrorCode]int
	// score ranks units with the same verdict inside one account.
	score float64
}

// Evaluate groups events into accounts sorted by auth_index, models sorted by
// verdict severity then requests desc.
func Evaluate(events []Event) []Account {
	units := buildUnits(events)
	for _, u := range units {
		u.finish()
	}
	for _, u := range units {
		judge(u, units)
	}
	return buildAccounts(units)
}

func buildUnits(events []Event) map[unitKey]*unit {
	units := map[unitKey]*unit{}
	for _, e := range events {
		if e.AuthIndex == "" {
			continue
		}
		model := usageidentity.AnalyticsModelForRequest(e.Model, e.RequestedModel)
		key := unitKey{e.AuthIndex, model}
		u := units[key]
		if u == nil {
			u = &unit{
				provider: e.Provider, authType: e.AuthType,
				health: ModelHealth{Model: model, Verdict: VerdictOK},
				codes:  map[ErrorCode]int{},
			}
			units[key] = u
		}
		if !e.Failed {
			u.health.Requests++
			if e.TTFTMS > 0 {
				u.ttfts = append(u.ttfts, e.TTFTMS)
			}
			continue
		}
		code, counted := Classify(e.StatusCode, e.HeaderErrorCode, e.FailBody)
		u.codes[ErrorCode{Code: code, Counted: counted}]++
		if counted {
			u.health.Requests++
			u.health.Failures++
		}
	}
	return units
}

// finish derives rates, medians and the top error codes from collected events.
func (u *unit) finish() {
	h := &u.health
	if h.Requests > 0 {
		h.FailureRate = float64(h.Failures) / float64(h.Requests)
	}
	h.TTFTSamples = len(u.ttfts)
	h.MedianTTFTMS = medianInt(u.ttfts)

	codes := make([]ErrorCode, 0, len(u.codes))
	for k, n := range u.codes {
		k.Count = n
		codes = append(codes, k)
	}
	sort.Slice(codes, func(i, j int) bool {
		if codes[i].Count != codes[j].Count {
			return codes[i].Count > codes[j].Count
		}
		if codes[i].Code != codes[j].Code {
			return codes[i].Code < codes[j].Code
		}
		return codes[i].Counted && !codes[j].Counted
	})
	if len(codes) > MaxErrorCodes {
		codes = codes[:MaxErrorCodes]
	}
	h.ErrorCodes = codes
}

func judge(u *unit, units map[unitKey]*unit) {
	h := &u.health
	var rates []float64
	var ttfts []int64
	for key, p := range units {
		if key.model != h.Model || p == u || p.provider != u.provider || p.authType != u.authType {
			continue
		}
		if p.health.Requests < MinPeerRequests {
			continue
		}
		h.PeerCount++
		rates = append(rates, p.health.FailureRate)
		if p.health.TTFTSamples > 0 {
			ttfts = append(ttfts, p.health.MedianTTFTMS)
		}
	}
	if h.PeerCount == 0 {
		return
	}
	h.PeerMedianFailureRate = medianFloat(rates)
	h.PeerMedianTTFTMS = medianInt(ttfts)

	switch {
	case h.Failures >= MinFailures &&
		h.FailureRate >= MinFailureRate &&
		h.FailureRate >= h.PeerMedianFailureRate+MinFailureRateAbovePeers:
		h.Verdict = VerdictFailing
		u.score = h.FailureRate
	case h.TTFTSamples >= MinTTFTSamples && len(ttfts) > 0 &&
		float64(h.MedianTTFTMS) >= SlowTTFTRatio*float64(h.PeerMedianTTFTMS) &&
		h.MedianTTFTMS-h.PeerMedianTTFTMS >= MinSlowTTFTGapMS:
		h.Verdict = VerdictSlow
		u.score = float64(h.MedianTTFTMS) / float64(h.PeerMedianTTFTMS)
	}
}

func severity(verdict string) int {
	switch verdict {
	case VerdictFailing:
		return 2
	case VerdictSlow:
		return 1
	}
	return 0
}

func buildAccounts(units map[unitKey]*unit) []Account {
	byAuth := map[string][]*unit{}
	for key, u := range units {
		byAuth[key.authIndex] = append(byAuth[key.authIndex], u)
	}
	accounts := make([]Account, 0, len(byAuth))
	for auth, list := range byAuth {
		sort.Slice(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if sa, sb := severity(a.health.Verdict), severity(b.health.Verdict); sa != sb {
				return sa > sb
			}
			if a.health.Requests != b.health.Requests {
				return a.health.Requests > b.health.Requests
			}
			return a.health.Model < b.health.Model
		})
		account := Account{
			AuthIndex: auth, Provider: list[0].provider, AuthType: list[0].authType,
			Verdict: VerdictOK, Models: make([]ModelHealth, 0, len(list)),
		}
		var best *unit
		for _, u := range list {
			account.Models = append(account.Models, u.health)
			sev := severity(u.health.Verdict)
			if sev == 0 {
				continue
			}
			if best == nil || sev > severity(best.health.Verdict) ||
				(sev == severity(best.health.Verdict) && u.score > best.score) {
				best = u
			}
		}
		if best != nil {
			account.Verdict = best.health.Verdict
			account.VerdictModel = best.health.Model
		}
		accounts = append(accounts, account)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].AuthIndex < accounts[j].AuthIndex })
	return accounts
}

func medianInt(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func medianFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}
