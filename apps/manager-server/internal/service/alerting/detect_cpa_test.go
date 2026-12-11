package alerting

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestCPAReachabilityTiming(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	pollErr := &CPAError{Method: "GET", Path: "/v8/management/credentials", StatusCode: 502}

	var r CPAReachability
	r.RecordPoll(base, nil)
	if r.Failing() || r.Conditions(base) != nil {
		t.Fatal("a successful poll must not be failing")
	}
	for minute := 1; minute <= 5; minute++ {
		r.RecordPoll(base.Add(time.Duration(minute)*time.Minute), pollErr)
	}
	if !r.Failing() {
		t.Fatal("failed polls must report failing")
	}
	if got := r.Conditions(base.Add(4*time.Minute + 59*time.Second)); got != nil {
		t.Fatalf("at 4:59: %+v, want nothing", got)
	}
	got := r.Conditions(base.Add(5*time.Minute + time.Second))
	if len(got) != 1 {
		t.Fatalf("at 5:01: %+v, want cpa_unreachable", got)
	}
	want := Condition{Key: KindCPAUnreachable, Kind: KindCPAUnreachable, Severity: SeverityCritical,
		Data: AlertData{LastPollAtMS: base.UnixMilli(), LastError: "GET /v8/management/credentials: HTTP 502"}}
	if got[0] != want {
		t.Fatalf("condition = %+v, want %+v", got[0], want)
	}

	r.RecordPoll(base.Add(6*time.Minute), nil)
	if r.Failing() || r.Conditions(base.Add(6*time.Minute)) != nil || r.LastError() != "" {
		t.Fatal("a successful poll must end the outage")
	}
	if !r.LastSuccess().Equal(base.Add(6 * time.Minute)) {
		t.Fatalf("last success = %v", r.LastSuccess())
	}
}

func TestCPAReachabilityWithoutEverSucceeding(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var r CPAReachability
	r.RecordPoll(base, errors.New("dial tcp: connection refused"))
	r.RecordPoll(base.Add(time.Minute), errors.New("dial tcp: connection refused"))

	if got := r.Conditions(base.Add(4*time.Minute + 59*time.Second)); got != nil {
		t.Fatalf("at 4:59 from the first failure: %+v, want nothing", got)
	}
	got := r.Conditions(base.Add(5*time.Minute + time.Second))
	if len(got) != 1 || got[0].Data.LastPollAtMS != 0 {
		t.Fatalf("at 5:01: %+v, want cpa_unreachable without a last poll time", got)
	}
}

func TestCPAReachabilityPauseIsNoOutage(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	pollErr := &CPAError{Method: "GET", Path: "/v8/management/credentials", StatusCode: 502}
	var r CPAReachability
	r.RecordPoll(base, nil)

	// Polling pauses for ten minutes; the first failure after it starts the
	// outage, and the last successful poll is still reported.
	r.Pause()
	resumed := base.Add(10 * time.Minute)
	r.RecordPoll(resumed, pollErr)
	if got := r.Conditions(resumed.Add(4*time.Minute + 59*time.Second)); got != nil {
		t.Fatalf("4:59 after resuming: %+v, want nothing", got)
	}
	got := r.Conditions(resumed.Add(5*time.Minute + time.Second))
	if len(got) != 1 || got[0].Data.LastPollAtMS != base.UnixMilli() {
		t.Fatalf("5:01 after resuming: %+v", got)
	}

	// A pause during an outage restarts its timing too.
	r.Pause()
	again := resumed.Add(20 * time.Minute)
	r.RecordPoll(again, pollErr)
	if got := r.Conditions(again.Add(time.Minute)); got != nil {
		t.Fatalf("a minute after the second resume: %+v, want nothing", got)
	}
}

func TestCPAReachabilityErrorTextIsAllowlisted(t *testing.T) {
	const managementKey = "mgmt-secret-key-123"
	var r CPAReachability
	r.RecordPoll(time.Unix(0, 0), fmt.Errorf("resolve: key %s rejected", managementKey))
	if r.LastError() != cpaPollFailedError {
		t.Fatalf("a non-CPAError must be reduced to a fixed text, got %q", r.LastError())
	}

	wrapped := fmt.Errorf("poll: %w", &CPAError{Method: "GET", Path: "/v8/management/routing/profiles", Reason: CPAErrorInvalidJSON})
	r.RecordPoll(time.Unix(60, 0), wrapped)
	if r.LastError() != "GET /v8/management/routing/profiles: invalid JSON" {
		t.Fatalf("last error = %q", r.LastError())
	}
	cond := r.Conditions(time.Unix(600, 0))
	assertNoSecrets(t, []string{r.LastError(), fmt.Sprintf("%+v", cond)}, managementKey)
}
