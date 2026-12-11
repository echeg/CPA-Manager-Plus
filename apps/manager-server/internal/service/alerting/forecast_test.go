package alerting

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

var forecastNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// fcCred is a forecast test credential: its weekly used percent now and its
// burn in percentage points per hour, from which the sample history is
// built.
type fcCred struct {
	provider string
	plan     string
	used     float64
	burn     float64
	resetIn  time.Duration // zero: reset a week away
	// history is how far back samples go, one per hour plus one at now
	// (zero: 2 h).
	history time.Duration
	blocked bool
	// retryIn is next_retry_after from now for a blocked credential.
	retryIn time.Duration
	// blockedFor is how long a blocked credential has been blocked: its
	// samples rise by burn until then and stay flat since (burn zero: flat).
	// A blocked credential's weekly used is used, or 100 when unset.
	blockedFor time.Duration
}

func (c fcCred) state(i int) CredentialState {
	provider := c.provider
	if provider == "" {
		provider = ProviderClaude
	}
	resetIn := c.resetIn
	if resetIn == 0 {
		resetIn = 7 * 24 * time.Hour
	}
	state := CredentialState{
		Provider:  provider,
		AuthIndex: fmt.Sprintf("%s-%d", provider, i),
		AuthType:  AuthTypeOAuth,
		Status:    "active",
		PlanType:  c.plan,
		Weekly:    WeeklyWindow{Known: true, UsedPercent: c.used, ResetAt: forecastNow.Add(resetIn)},
	}
	if c.blocked {
		state.Status = "error"
		state.QuotaBlocked = true
		state.Unavailable = true
		if c.used == 0 {
			state.Weekly.UsedPercent = 100
		}
		if c.retryIn > 0 {
			state.NextRetryAfter = forecastNow.Add(c.retryIn)
		}
	}
	return state
}

// buildForecast records hourly polls for every credential over its history
// and returns the final credentials and samples.
func buildForecast(t *testing.T, creds []fcCred) ([]CredentialState, *ForecastSamples) {
	t.Helper()
	samples := NewForecastSamples()
	var longest time.Duration
	for _, c := range creds {
		h := c.history
		if h == 0 {
			h = 2 * time.Hour
		}
		if h > longest {
			longest = h
		}
	}
	var final []CredentialState
	for back := longest; back >= 0; back -= time.Hour {
		at := forecastNow.Add(-back)
		poll := make([]CredentialState, 0, len(creds))
		for i, c := range creds {
			h := c.history
			if h == 0 {
				h = 2 * time.Hour
			}
			state := c.state(i)
			if back > h {
				// not observed yet: an unknown window adds no sample
				state.Weekly = WeeklyWindow{}
			} else if !c.blocked {
				state.Weekly.UsedPercent = c.used - c.burn*back.Hours()
			} else if back > c.blockedFor {
				state.Weekly.UsedPercent -= c.burn * (back - c.blockedFor).Hours()
			}
			poll = append(poll, state)
		}
		samples.Record(at, poll)
		final = poll
	}
	return final, samples
}

func TestForecast(t *testing.T) {
	unweighted := func(string, string) float64 { return 1 }
	cases := []struct {
		name    string
		creds   []fcCred
		weights WeightFunc
		horizon time.Duration
		want    []ForecastResult
	}{
		{
			name:    "a steady burn empties at the expected step",
			creds:   []fcCred{{used: 50, burn: 5}},
			horizon: 12 * time.Hour,
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(10 * time.Hour).UnixMilli(), RemainingPercent: 50, BurnPerHour: 5}},
		},
		{
			name:    "a reset inside the horizon postpones exhaustion",
			creds:   []fcCred{{used: 50, burn: 5, resetIn: 6 * time.Hour}},
			horizon: 48 * time.Hour,
			// at 6 h: 20 left, +80 back (50 + 5·6) = 100, then 20 h more
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(26 * time.Hour).UnixMilli(), RemainingPercent: 50, BurnPerHour: 5}},
		},
		{
			name:    "a reset inside the 12 h horizon keeps the pool beyond it",
			creds:   []fcCred{{used: 50, burn: 5, resetIn: 6 * time.Hour}},
			horizon: 12 * time.Hour,
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastNotWithinHorizon,
				RemainingPercent: 50, BurnPerHour: 5}},
		},
		{
			name: "weights: one idle pro_20x outweighs four busy plus",
			creds: []fcCred{
				{provider: ProviderCodex, plan: "pro", used: 50},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
			},
			horizon: 12 * time.Hour,
			// R = 50 + 4·0.05·50 = 60, B = 4·0.05·10 = 2 -> 30 h; capacity 120
			want: []ForecastResult{{Provider: ProviderCodex, Status: ForecastNotWithinHorizon,
				RemainingPercent: 50, BurnPerHour: 1.7}},
		},
		{
			name: "weights: the same pool unweighted runs out in 6.25 h",
			creds: []fcCred{
				{provider: ProviderCodex, plan: "pro", used: 50},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
				{provider: ProviderCodex, plan: "plus", used: 50, burn: 10},
			},
			weights: unweighted,
			horizon: 12 * time.Hour,
			// R = 250, B = 40
			want: []ForecastResult{{Provider: ProviderCodex, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(6*time.Hour + 15*time.Minute).UnixMilli(), RemainingPercent: 50, BurnPerHour: 8}},
		},
		{
			name:    "an ETA inside the resolve margin past the horizon is held, not reported",
			creds:   []fcCred{{used: 50, burn: 4}},
			horizon: 12 * time.Hour,
			// 50/4 = 12.5 h: past the 12 h horizon, inside its 1.2 h margin
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastNotWithinHorizon,
				RemainingPercent: 50, BurnPerHour: 4, HoldETAAtMS: forecastNow.Add(12*time.Hour + 30*time.Minute).UnixMilli()}},
		},
		{
			name:    "an ETA past the resolve margin is not held",
			creds:   []fcCred{{used: 50, burn: 3.5}},
			horizon: 12 * time.Hour,
			// 50/3.5 = 14.3 h: past the 13.2 h resolve horizon
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastNotWithinHorizon,
				RemainingPercent: 50, BurnPerHour: 3.5}},
		},
		{
			name:    "a flat idle credential over 7 h burns 0",
			creds:   []fcCred{{used: 30, history: 7 * time.Hour}},
			horizon: 12 * time.Hour,
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastNotWithinHorizon,
				RemainingPercent: 70, BurnPerHour: 0}},
		},
		{
			name: "a weekly-blocked credential needs no coverage and comes back in full at its reset",
			creds: []fcCred{
				{used: 90, burn: 10},
				{blocked: true, retryIn: 30 * time.Minute, resetIn: 30 * time.Minute},
			},
			horizon: 12 * time.Hour,
			// R = 10, B = 10; 5 left at 30 min, +100 = 105, then 10.5 h more
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(11 * time.Hour).UnixMilli(), RemainingPercent: 5, BurnPerHour: 5}},
		},
		{
			name: "a short-window block gives back only the weekly capacity left",
			creds: []fcCred{
				{used: 90, burn: 10},
				{blocked: true, used: 70, retryIn: 30 * time.Minute},
			},
			horizon: 12 * time.Hour,
			// R = 10, B = 10; 5 left at 30 min, +30 (100-70) = 35, then 3.5 h more
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(4 * time.Hour).UnixMilli(), RemainingPercent: 5, BurnPerHour: 5}},
		},
		{
			name: "a short-window block returns the rest at the weekly reset",
			creds: []fcCred{
				{used: 90, burn: 10},
				{blocked: true, used: 70, retryIn: 30 * time.Minute, resetIn: 3 * time.Hour},
			},
			horizon: 12 * time.Hour,
			// 35 at 30 min, 10 at 3 h, +70 = 80, then 8 h more
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(11 * time.Hour).UnixMilli(), RemainingPercent: 5, BurnPerHour: 5}},
		},
		{
			name: "a newly blocked credential's demand stays in the pool burn",
			creds: []fcCred{
				{used: 50, burn: 2, history: 6 * time.Hour},
				{blocked: true, burn: 6, blockedFor: 2 * time.Hour, retryIn: 24 * time.Hour, history: 6 * time.Hour},
			},
			horizon: 12 * time.Hour,
			// the blocked slope over 6 h is (100-76)/6 = 4: R = 50, B = 6 -> 8.5 h
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(8*time.Hour + 30*time.Minute).UnixMilli(), RemainingPercent: 25, BurnPerHour: 3}},
		},
		{
			name: "a blocked credential without a known return stays exhausted",
			creds: []fcCred{
				{used: 90, burn: 10},
				{blocked: true, retryIn: 0, resetIn: -time.Hour},
			},
			horizon: 12 * time.Hour,
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(time.Hour).UnixMilli(), RemainingPercent: 5, BurnPerHour: 5}},
		},
		{
			name:    "an entirely blocked pool is empty now",
			creds:   []fcCred{{blocked: true, retryIn: 24 * time.Hour}},
			horizon: 12 * time.Hour,
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.UnixMilli(), RemainingPercent: 0, BurnPerHour: 0}},
		},
		{
			name:    "a weekly reset that already passed counts as unused",
			creds:   []fcCred{{used: 95, resetIn: -time.Hour}},
			horizon: 12 * time.Hour,
			want: []ForecastResult{{Provider: ProviderClaude, Status: ForecastNotWithinHorizon,
				RemainingPercent: 100, BurnPerHour: 0}},
		},
		{
			name:    "providers are forecast separately",
			creds:   []fcCred{{used: 50, burn: 5}, {provider: ProviderCodex, plan: "plus", used: 10}},
			horizon: 12 * time.Hour,
			want: []ForecastResult{
				{Provider: ProviderClaude, Status: ForecastOK, ETAAtMS: forecastNow.Add(10 * time.Hour).UnixMilli(), RemainingPercent: 50, BurnPerHour: 5},
				{Provider: ProviderCodex, Status: ForecastNotWithinHorizon, RemainingPercent: 90, BurnPerHour: 0},
			},
		},
		{
			name:    "no subscriptions give no result",
			creds:   nil,
			horizon: 12 * time.Hour,
			want:    []ForecastResult{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credentials, samples := buildForecast(t, tc.creds)
			got := Forecast(forecastNow, credentials, samples, tc.weights, tc.horizon)
			for i := range tc.want {
				tc.want[i].HorizonHours = int(tc.horizon / time.Hour)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Forecast() =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestForecastCoverage(t *testing.T) {
	cases := []struct {
		name string
		span time.Duration
		want string
	}{
		{"59 min is insufficient", 59 * time.Minute, ForecastInsufficientData},
		{"61 min gives a result", 61 * time.Minute, ForecastNotWithinHorizon},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cred := fcCred{used: 40}.state(0)
			samples := NewForecastSamples()
			samples.Record(forecastNow.Add(-tc.span), []CredentialState{cred})
			samples.Record(forecastNow, []CredentialState{cred})
			got := Forecast(forecastNow, []CredentialState{cred}, samples, nil, 12*time.Hour)
			if len(got) != 1 || got[0].Status != tc.want {
				t.Fatalf("Forecast() = %+v, want status %s", got, tc.want)
			}
		})
	}
}

func TestForecastAuthFailure(t *testing.T) {
	revoked := func(c *CredentialState) {
		c.Status = "error"
		c.Unavailable = true
		c.RequiresSignIn = true
	}
	cases := []struct {
		name  string
		fail  func(*CredentialState)
		other fcCred
		// down is whether the failed credential is an auth failure
		down bool
		want ForecastResult
	}{
		{
			// R = 50, B = 5 -> 10 h; without it the pool would last 30 h
			name:  "a revoked credential adds no remaining capacity",
			fail:  revoked,
			other: fcCred{used: 50},
			down:  true,
			want: ForecastResult{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(10 * time.Hour).UnixMilli(), RemainingPercent: 25, BurnPerHour: 2.5},
		},
		{
			// a passed weekly reset would otherwise count it as unused
			name:  "a revoked credential past its weekly reset stays out of the pool",
			fail:  revoked,
			other: fcCred{used: 95, resetIn: -time.Hour},
			down:  true,
			want: ForecastResult{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(10 * time.Hour).UnixMilli(), RemainingPercent: 25, BurnPerHour: 2.5},
		},
		{
			name: "a revoked credential without quota data needs no coverage",
			fail: func(c *CredentialState) {
				revoked(c)
				c.Weekly = WeeklyWindow{}
			},
			other: fcCred{used: 50},
			down:  true,
			want: ForecastResult{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(10 * time.Hour).UnixMilli(), RemainingPercent: 25, BurnPerHour: 2.5},
		},
		{
			name: "a 401 cooldown adds no remaining capacity",
			fail: func(c *CredentialState) {
				c.Status = "error"
				c.Unavailable = true
				c.StatusMessage = "unauthorized"
				c.NextRetryAfter = forecastNow.Add(30 * time.Minute)
			},
			other: fcCred{used: 50},
			down:  true,
			want: ForecastResult{Provider: ProviderClaude, Status: ForecastOK,
				ETAAtMS: forecastNow.Add(10 * time.Hour).UnixMilli(), RemainingPercent: 25, BurnPerHour: 2.5},
		},
		{
			// R = 50 + 50 = 100, B = 5 -> 20 h
			name: "a transient 5xx cooldown still counts as capacity",
			fail: func(c *CredentialState) {
				c.Status = "error"
				c.Unavailable = true
				c.StatusMessage = "internal_server_error"
				c.NextRetryAfter = forecastNow.Add(time.Minute)
			},
			other: fcCred{used: 50},
			want: ForecastResult{Provider: ProviderClaude, Status: ForecastNotWithinHorizon,
				RemainingPercent: 50, BurnPerHour: 2.5},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credentials, samples := buildForecast(t, []fcCred{{used: 50, burn: 5}, tc.other})
			tc.fail(&credentials[1])
			if _, down := credentials[1].AuthFailure(); down != tc.down {
				t.Fatalf("AuthFailure() = %v for %+v", down, credentials[1])
			}
			got := Forecast(forecastNow, credentials, samples, nil, 12*time.Hour)
			tc.want.HorizonHours = 12
			if len(got) != 1 || !reflect.DeepEqual(got[0], tc.want) {
				t.Fatalf("Forecast() =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestForecastInsufficientData(t *testing.T) {
	t.Run("one uncovered credential makes the provider insufficient", func(t *testing.T) {
		credentials, samples := buildForecast(t, []fcCred{{used: 10}, {used: 10}})
		fresh := fcCred{used: 10}.state(2)
		credentials = append(credentials, fresh)
		samples.Record(forecastNow, credentials)
		got := Forecast(forecastNow, credentials, samples, nil, 12*time.Hour)
		if len(got) != 1 || got[0].Status != ForecastInsufficientData {
			t.Fatalf("Forecast() = %+v, want insufficient_data", got)
		}
	})
	t.Run("an unknown weekly window is insufficient", func(t *testing.T) {
		credentials, samples := buildForecast(t, []fcCred{{used: 10}})
		credentials[0].Weekly = WeeklyWindow{}
		got := Forecast(forecastNow, credentials, samples, nil, 12*time.Hour)
		if len(got) != 1 || got[0].Status != ForecastInsufficientData {
			t.Fatalf("Forecast() = %+v, want insufficient_data", got)
		}
	})
	t.Run("disabled and API-key credentials are ignored", func(t *testing.T) {
		credentials, samples := buildForecast(t, []fcCred{{used: 10}})
		credentials = append(credentials,
			CredentialState{Provider: ProviderClaude, AuthIndex: "disabled", AuthType: AuthTypeOAuth, Disabled: true},
			CredentialState{Provider: ProviderClaude, AuthIndex: "key", AuthType: AuthTypeAPIKey},
		)
		got := Forecast(forecastNow, credentials, samples, nil, 12*time.Hour)
		if len(got) != 1 || got[0].Status != ForecastNotWithinHorizon || got[0].RemainingPercent != 90 {
			t.Fatalf("Forecast() = %+v, want one not_within_horizon result at 90%%", got)
		}
	})
}

func TestForecastSamplesRecord(t *testing.T) {
	reset := forecastNow.Add(3 * 24 * time.Hour)
	cred := func(used float64, resetAt time.Time) CredentialState {
		return CredentialState{Provider: ProviderClaude, AuthIndex: "a", AuthType: AuthTypeOAuth,
			Weekly: WeeklyWindow{Known: true, UsedPercent: used, ResetAt: resetAt}}
	}

	t.Run("a drop in used starts a new cycle and clears the slope", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-2*time.Hour), []CredentialState{cred(80, reset)})
		s.Record(forecastNow.Add(-time.Hour), []CredentialState{cred(90, reset)})
		s.Record(forecastNow, []CredentialState{cred(5, reset.Add(7*24*time.Hour))})
		got := s.Samples("a")
		if len(got) != 1 || got[0].UsedPercent != 5 {
			t.Fatalf("Samples() = %+v, want only the new-cycle sample", got)
		}
		if burn := burnPerHour(forecastNow, got); burn != 0 {
			t.Fatalf("burn = %v, want 0", burn)
		}
	})
	t.Run("a reset moving forward starts a new cycle", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-time.Hour), []CredentialState{cred(0, reset)})
		s.Record(forecastNow, []CredentialState{cred(0, reset.Add(7*24*time.Hour))})
		if got := s.Samples("a"); len(got) != 1 {
			t.Fatalf("Samples() = %+v, want one sample", got)
		}
	})
	t.Run("jitter in used and reset keeps the cycle", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-time.Hour), []CredentialState{cred(40, reset)})
		s.Record(forecastNow, []CredentialState{cred(39.5, reset.Add(2*time.Second))})
		if got := s.Samples("a"); len(got) != 2 {
			t.Fatalf("Samples() = %+v, want two samples", got)
		}
	})
	t.Run("samples older than 24 h are dropped", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-25*time.Hour), []CredentialState{cred(10, reset)})
		s.Record(forecastNow.Add(-23*time.Hour), []CredentialState{cred(11, reset)})
		s.Record(forecastNow, []CredentialState{cred(12, reset)})
		got := s.Samples("a")
		if len(got) != 2 || !got[0].At.Equal(forecastNow.Add(-23*time.Hour)) {
			t.Fatalf("Samples() = %+v, want the last two", got)
		}
		if c := coverage(got); c != 23*time.Hour {
			t.Fatalf("coverage = %v, want 23h", c)
		}
	})
	t.Run("a credential missing from the poll loses its samples", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-time.Hour), []CredentialState{cred(10, reset)})
		s.Record(forecastNow, nil)
		if got := s.Samples("a"); len(got) != 0 {
			t.Fatalf("Samples() = %+v, want none", got)
		}
	})
	t.Run("an unknown window keeps earlier samples", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-time.Hour), []CredentialState{cred(10, reset)})
		unknown := cred(0, time.Time{})
		unknown.Weekly = WeeklyWindow{}
		s.Record(forecastNow, []CredentialState{unknown})
		if got := s.Samples("a"); len(got) != 1 {
			t.Fatalf("Samples() = %+v, want the earlier sample", got)
		}
	})
	t.Run("the slope uses only the last 6 h", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow.Add(-10*time.Hour), []CredentialState{cred(0, reset)})
		s.Record(forecastNow.Add(-6*time.Hour), []CredentialState{cred(40, reset)})
		s.Record(forecastNow, []CredentialState{cred(46, reset)})
		if burn := burnPerHour(forecastNow, s.Samples("a")); burn != 1 {
			t.Fatalf("burn = %v, want 1", burn)
		}
	})
	t.Run("reset drops everything", func(t *testing.T) {
		s := NewForecastSamples()
		s.Record(forecastNow, []CredentialState{cred(10, reset)})
		s.Reset()
		if got := s.Samples("a"); len(got) != 0 {
			t.Fatalf("Samples() = %+v, want none", got)
		}
	})
}

func TestForecastConditions(t *testing.T) {
	eta := forecastNow.Add(5 * time.Hour).UnixMilli()
	results := []ForecastResult{
		{Provider: ProviderClaude, Status: ForecastOK, ETAAtMS: eta, RemainingPercent: 20, BurnPerHour: 4, HorizonHours: 12},
		{Provider: ProviderCodex, Status: ForecastNotWithinHorizon, RemainingPercent: 80, BurnPerHour: 1, HorizonHours: 12},
	}
	got, ok := ForecastConditions(results, nil)
	want := []Condition{
		{Key: "forecast:claude", Kind: KindForecast, Severity: SeverityWarning,
			Data: AlertData{Provider: ProviderClaude, ETAAtMS: eta, RemainingPercent: 20, BurnPerHour: 4, HorizonHours: 12}},
		{Key: "forecast:codex", Kind: KindForecast, Severity: SeverityNone,
			Data: AlertData{Provider: ProviderCodex, RemainingPercent: 80, BurnPerHour: 1, HorizonHours: 12}},
	}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("ForecastConditions() = %+v, %v; want %+v, true", got, ok, want)
	}

	results[1].Status = ForecastInsufficientData
	if got, ok := ForecastConditions(results, nil); ok || got != nil {
		t.Fatalf("ForecastConditions() with insufficient data = %+v, %v; want nil, false", got, ok)
	}

	// End to end through the engine: the firing forecast resolves with the
	// horizon once the pool lasts beyond it.
	engine := NewEngine(State{})
	conds, _ := ForecastConditions(results[:1], nil)
	if tr := engine.Apply(forecastNow, KindForecast, conds); len(tr) != 1 || tr[0].Type != TransitionFired {
		t.Fatalf("fire transitions = %+v", tr)
	}
	results[0].Status = ForecastNotWithinHorizon
	conds, _ = ForecastConditions(results[:1], nil)
	tr := engine.Apply(forecastNow.Add(time.Minute), KindForecast, conds)
	if len(tr) != 1 || tr[0].Type != TransitionResolved || tr[0].Data.HorizonHours != 12 {
		t.Fatalf("resolve transitions = %+v", tr)
	}
}

func TestForecaster(t *testing.T) {
	f := NewForecaster()
	cred := fcCred{used: 50}.state(0)
	f.Record(forecastNow.Add(-2*time.Hour), []CredentialState{cred})
	f.Record(forecastNow, []CredentialState{cred})
	conds, ok := f.Evaluate(forecastNow, []CredentialState{cred}, 12*time.Hour, nil)
	if !ok || len(conds) != 1 || conds[0].Severity != SeverityNone {
		t.Fatalf("Evaluate() = %+v, %v", conds, ok)
	}
	latest := f.Latest()
	if len(latest) != 1 || latest[0].Status != ForecastNotWithinHorizon {
		t.Fatalf("Latest() = %+v", latest)
	}
	f.Reset()
	if len(f.Latest()) != 0 {
		t.Fatalf("Latest() after Reset = %+v", f.Latest())
	}
	if _, ok := f.Evaluate(forecastNow, []CredentialState{cred}, 12*time.Hour, nil); ok {
		t.Fatal("Evaluate() after Reset should report insufficient data")
	}
}

// A firing forecast does not flap while its ETA wobbles around the horizon:
// it resolves only once the ETA is past the horizon by the resolve margin.
func TestForecastConditionsHysteresis(t *testing.T) {
	inside := forecastNow.Add(11 * time.Hour).UnixMilli()
	held := forecastNow.Add(12*time.Hour + 30*time.Minute).UnixMilli()
	result := func(status string, eta, hold int64) []ForecastResult {
		return []ForecastResult{{Provider: ProviderClaude, Status: status, ETAAtMS: eta, HoldETAAtMS: hold,
			RemainingPercent: 40, BurnPerHour: 3, HorizonHours: 12}}
	}

	// Not firing: a held ETA does not fire.
	conds, ok := ForecastConditions(result(ForecastNotWithinHorizon, 0, held), func(string) bool { return false })
	if !ok || len(conds) != 1 || conds[0].Severity != SeverityNone {
		t.Fatalf("held ETA without a firing key = %+v, %v; want SeverityNone", conds, ok)
	}

	engine := NewEngine(State{})
	steps := []struct {
		results []ForecastResult
		want    []string
	}{
		{result(ForecastOK, inside, 0), []string{TransitionFired}},
		{result(ForecastNotWithinHorizon, 0, held), nil},
		{result(ForecastOK, inside, 0), nil},
		{result(ForecastNotWithinHorizon, 0, held), nil},
		{result(ForecastNotWithinHorizon, 0, 0), []string{TransitionResolved}},
		{result(ForecastNotWithinHorizon, 0, held), nil},
	}
	for i, step := range steps {
		conds, _ := ForecastConditions(step.results, engine.IsFiring)
		transitions := engine.Apply(forecastNow.Add(time.Duration(i)*time.Minute), KindForecast, conds)
		var got []string
		for _, tr := range transitions {
			got = append(got, tr.Type)
		}
		if !reflect.DeepEqual(got, step.want) {
			t.Fatalf("step %d transitions = %v, want %v", i, got, step.want)
		}
	}
}
