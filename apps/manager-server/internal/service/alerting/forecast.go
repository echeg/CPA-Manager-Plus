package alerting

import (
	"math"
	"sort"
	"time"
)

const (
	// forecastStep is the simulation step.
	forecastStep = 15 * time.Minute
	// forecastSlopeWindow is how far back the per-credential burn is measured.
	forecastSlopeWindow = 6 * time.Hour
	// forecastSampleRetention bounds the in-memory sample history.
	forecastSampleRetention = 24 * time.Hour
	// forecastMinCoverage is the sample span every non-blocked credential
	// needs before the forecast reports a result.
	forecastMinCoverage = time.Hour
	// forecastCycleUsedTolerance ignores rounding jitter: used must drop by
	// more than this many percentage points to start a new cycle.
	forecastCycleUsedTolerance = 1.0
	// forecastCycleResetTolerance ignores jitter of a reset time derived from
	// "reset after seconds": the reset must move forward by more than this to
	// start a new cycle.
	forecastCycleResetTolerance = 10 * time.Minute
)

// Forecast statuses.
const (
	ForecastOK               = "ok"
	ForecastNotWithinHorizon = "not_within_horizon"
	ForecastInsufficientData = "insufficient_data"
)

// forecastProviders are the providers forecast, in result order.
var forecastProviders = []string{ProviderClaude, ProviderCodex}

// ForecastSample is the weekly window of one credential at one poll.
type ForecastSample struct {
	At          time.Time
	UsedPercent float64
	// ResetAt is zero when the reset time is unknown.
	ResetAt time.Time
}

// ForecastResult is the forecast of one provider's subscription pool.
// RemainingPercent and BurnPerHour are plan-weighted and normalised to the
// whole pool: 100% is every credential unused.
type ForecastResult struct {
	Provider         string  `json:"provider"`
	Status           string  `json:"status"`
	ETAAtMS          int64   `json:"eta_at_ms,omitempty"`
	RemainingPercent float64 `json:"remaining_percent"`
	BurnPerHour      float64 `json:"burn_per_hour"`
	HorizonHours     int     `json:"horizon_hours"`
	ComputedAtMS     int64   `json:"computed_at_ms"`
}

// WeightFunc returns the forecast weight of a credential; Weight is the
// default.
type WeightFunc func(provider, rawPlan string) float64

// ForecastSamples is the in-memory sample history, one slice per auth index
// holding only the current cycle, oldest first. It is not persisted: after a
// restart the forecast reports insufficient data until coverage builds up.
type ForecastSamples struct {
	byCredential map[string][]ForecastSample
}

// NewForecastSamples returns an empty sample history.
func NewForecastSamples() *ForecastSamples {
	return &ForecastSamples{byCredential: make(map[string][]ForecastSample)}
}

// Record adds one sample per subscription credential with a known weekly
// window from a successful poll at now. Samples older than 24 h are dropped,
// a new cycle (used drops or the reset moves forward) discards the earlier
// samples, and credentials absent from the poll lose their history. A
// credential whose window is unknown on this poll keeps its earlier samples.
func (s *ForecastSamples) Record(now time.Time, credentials []CredentialState) {
	if s.byCredential == nil {
		s.byCredential = make(map[string][]ForecastSample)
	}
	seen := make(map[string]bool, len(credentials))
	for _, c := range credentials {
		if !c.IsSubscription() || c.AuthIndex == "" {
			continue
		}
		seen[c.AuthIndex] = true
		samples := s.byCredential[c.AuthIndex]
		if c.Weekly.Known {
			sample := ForecastSample{At: now, UsedPercent: c.Weekly.UsedPercent, ResetAt: c.Weekly.ResetAt}
			if len(samples) > 0 && newCycle(samples[len(samples)-1], sample) {
				samples = nil
			}
			samples = append(samples, sample)
		}
		s.byCredential[c.AuthIndex] = dropOlderThan(samples, now.Add(-forecastSampleRetention))
	}
	for authIndex, samples := range s.byCredential {
		if !seen[authIndex] || len(samples) == 0 {
			delete(s.byCredential, authIndex)
		}
	}
}

// Samples returns a copy of the current-cycle samples of one credential.
func (s *ForecastSamples) Samples(authIndex string) []ForecastSample {
	if s == nil {
		return nil
	}
	return append([]ForecastSample(nil), s.byCredential[authIndex]...)
}

// Reset drops every sample, for example when the CPA base URL changes.
func (s *ForecastSamples) Reset() {
	s.byCredential = make(map[string][]ForecastSample)
}

func newCycle(last, next ForecastSample) bool {
	if next.UsedPercent < last.UsedPercent-forecastCycleUsedTolerance {
		return true
	}
	return !last.ResetAt.IsZero() && next.ResetAt.After(last.ResetAt.Add(forecastCycleResetTolerance))
}

func dropOlderThan(samples []ForecastSample, cutoff time.Time) []ForecastSample {
	i := 0
	for i < len(samples) && samples[i].At.Before(cutoff) {
		i++
	}
	if i == 0 {
		return samples
	}
	return append([]ForecastSample(nil), samples[i:]...)
}

// coverage is the span of the current-cycle samples.
func coverage(samples []ForecastSample) time.Duration {
	if len(samples) < 2 {
		return 0
	}
	return samples[len(samples)-1].At.Sub(samples[0].At)
}

// burnPerHour is the used-percent slope over the samples of the last 6 h, in
// percentage points per hour; a flat or falling value gives 0.
func burnPerHour(now time.Time, samples []ForecastSample) float64 {
	cutoff := now.Add(-forecastSlopeWindow)
	first := -1
	for i, s := range samples {
		if !s.At.Before(cutoff) {
			first = i
			break
		}
	}
	if first < 0 || first == len(samples)-1 {
		return 0
	}
	a, b := samples[first], samples[len(samples)-1]
	hours := b.At.Sub(a.At).Hours()
	if hours <= 0 {
		return 0
	}
	burn := (b.UsedPercent - a.UsedPercent) / hours
	if burn <= 0 || math.IsNaN(burn) || math.IsInf(burn, 0) {
		return 0
	}
	return burn
}

// forecastReset is capacity that comes back to the pool at a credential's
// reset.
type forecastReset struct {
	at     time.Time
	amount float64
}

// Forecast predicts, per provider, when the plan-weighted subscription pool
// runs out within horizon. It covers the enabled subscription credentials of
// the poll; a provider without any gives no result.
//
// The model:
//   - a quota_blocked credential counts as 100% used and burns nothing until
//     it returns (next_retry_after, else its weekly reset), and needs no
//     samples;
//   - every other credential needs >= 1 h of sample coverage in its current
//     cycle, else the provider's result is insufficient_data;
//   - a credential whose weekly reset already passed counts as unused;
//   - pool remaining R = Σ w·(100-used), pool burn B = Σ w·burn. B stays
//     constant: CPA moves an exhausted credential's traffic to the others;
//   - stepping 15 min to the horizon, R -= B·step, and at a credential's
//     reset R regains w·min(100, used + burn·(reset-now)); the pool is empty
//     at the first step where R <= 0.
func Forecast(now time.Time, credentials []CredentialState, samples *ForecastSamples, weights WeightFunc, horizon time.Duration) []ForecastResult {
	if weights == nil {
		weights = Weight
	}
	horizonHours := int(horizon / time.Hour)

	type pool struct {
		credentials  int
		insufficient bool
		capacity     float64
		remaining    float64
		burn         float64
		resets       []forecastReset
	}
	pools := make(map[string]*pool, len(forecastProviders))
	for _, c := range credentials {
		if !c.IsSubscription() || c.Disabled {
			continue
		}
		p := pools[c.Provider]
		if p == nil {
			p = &pool{}
			pools[c.Provider] = p
		}
		p.credentials++
		w := weights(c.Provider, c.PlanType)
		p.capacity += w * 100

		if c.QuotaBlocked {
			returnAt := c.NextRetryAfter
			if !returnAt.After(now) {
				returnAt = c.Weekly.ResetAt
			}
			if returnAt.After(now) {
				p.resets = append(p.resets, forecastReset{at: returnAt, amount: w * 100})
			}
			continue
		}

		history := samples.Samples(c.AuthIndex)
		if !c.Weekly.Known || coverage(history) < forecastMinCoverage {
			p.insufficient = true
			continue
		}
		used := clampPercent(c.Weekly.UsedPercent)
		if !c.Weekly.ResetAt.IsZero() && !c.Weekly.ResetAt.After(now) {
			used = 0 // the window reset since the credential was last observed
		}
		burn := burnPerHour(now, history)
		p.remaining += w * (100 - used)
		p.burn += w * burn
		if c.Weekly.ResetAt.After(now) {
			usedAtReset := math.Min(100, used+burn*c.Weekly.ResetAt.Sub(now).Hours())
			p.resets = append(p.resets, forecastReset{at: c.Weekly.ResetAt, amount: w * usedAtReset})
		}
	}

	results := make([]ForecastResult, 0, len(forecastProviders))
	for _, provider := range forecastProviders {
		p := pools[provider]
		if p == nil || p.credentials == 0 {
			continue
		}
		result := ForecastResult{Provider: provider, HorizonHours: horizonHours, ComputedAtMS: now.UnixMilli()}
		if p.insufficient {
			result.Status = ForecastInsufficientData
			results = append(results, result)
			continue
		}
		result.RemainingPercent = roundTenth(100 * p.remaining / p.capacity)
		result.BurnPerHour = roundTenth(100 * p.burn / p.capacity)
		if eta, ok := simulatePool(now, horizon, p.remaining, p.burn, p.capacity, p.resets); ok {
			result.Status = ForecastOK
			result.ETAAtMS = eta.UnixMilli()
		} else {
			result.Status = ForecastNotWithinHorizon
		}
		results = append(results, result)
	}
	return results
}

// simulatePool steps the pool forward and returns the first step time at
// which it is empty, or false when it lasts past the horizon.
func simulatePool(now time.Time, horizon time.Duration, remaining, burn, capacity float64, resets []forecastReset) (time.Time, bool) {
	if remaining <= 0 {
		return now, true
	}
	sort.Slice(resets, func(i, j int) bool { return resets[i].at.Before(resets[j].at) })
	next := 0
	stepHours := forecastStep.Hours()
	end := now.Add(horizon)
	for t := now.Add(forecastStep); !t.After(end); t = t.Add(forecastStep) {
		remaining -= burn * stepHours
		for next < len(resets) && !resets[next].at.After(t) {
			remaining = math.Min(capacity, remaining+resets[next].amount)
			next++
		}
		if remaining <= 0 {
			return t, true
		}
	}
	return time.Time{}, false
}

// ForecastConditions turns forecast results into forecast:<provider>
// conditions: warning when the pool runs out within the horizon, otherwise a
// SeverityNone condition that resolves a firing key with the horizon in its
// message. ok is false when any provider has insufficient data; the service
// must then not apply the forecast kind on this tick.
func ForecastConditions(results []ForecastResult) (conditions []Condition, ok bool) {
	conditions = make([]Condition, 0, len(results))
	for _, r := range results {
		if r.Status == ForecastInsufficientData {
			return nil, false
		}
		data := AlertData{
			Provider:         r.Provider,
			RemainingPercent: r.RemainingPercent,
			BurnPerHour:      r.BurnPerHour,
			HorizonHours:     r.HorizonHours,
		}
		severity := SeverityNone
		if r.Status == ForecastOK {
			severity = SeverityWarning
			data.ETAAtMS = r.ETAAtMS
		}
		conditions = append(conditions, Condition{
			Key:      KindForecast + ":" + r.Provider,
			Kind:     KindForecast,
			Severity: severity,
			Data:     data,
		})
	}
	return conditions, true
}

// Forecaster keeps the sample history and the latest result per provider for
// status. It is not safe for concurrent use: the service runs it on one
// goroutine.
type Forecaster struct {
	samples *ForecastSamples
	weights WeightFunc
	latest  []ForecastResult
}

// NewForecaster returns a forecaster; a nil weights uses Weight.
func NewForecaster(weights WeightFunc) *Forecaster {
	return &Forecaster{samples: NewForecastSamples(), weights: weights}
}

// Record adds the samples of a successful poll.
func (f *Forecaster) Record(now time.Time, credentials []CredentialState) {
	f.samples.Record(now, credentials)
}

// Evaluate forecasts the pools, keeps the results for status and returns the
// conditions and whether the forecast kind may be applied on this tick.
func (f *Forecaster) Evaluate(now time.Time, credentials []CredentialState, horizon time.Duration) ([]Condition, bool) {
	f.latest = Forecast(now, credentials, f.samples, f.weights, horizon)
	return ForecastConditions(f.latest)
}

// Latest returns a copy of the latest result per provider.
func (f *Forecaster) Latest() []ForecastResult {
	return append([]ForecastResult(nil), f.latest...)
}

// Reset drops the samples and the latest results.
func (f *Forecaster) Reset() {
	f.samples.Reset()
	f.latest = nil
}

func clampPercent(value float64) float64 {
	switch {
	case math.IsNaN(value) || value < 0:
		return 0
	case value > 100:
		return 100
	default:
		return value
	}
}

func roundTenth(value float64) float64 {
	return math.Round(value*10) / 10
}
