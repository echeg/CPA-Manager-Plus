package accounthealth

import (
	"math"
	"testing"
)

const (
	testModel      = "gpt-6.3-astra"
	overloadedBody = `{"error":{"code":"server_is_overloaded","type":"service_unavailable_error"}}`
	quotaBody      = `{"error":{"type":"usage_limit_reached"}}`
)

func ev(auth, model string, failed bool, status int, body string, ttft int64) Event {
	return Event{
		AuthIndex: auth, Provider: "codex", AuthType: "oauth",
		Model: model, RequestedModel: model,
		Failed: failed, StatusCode: status, FailBody: body, TTFTMS: ttft,
	}
}

func repeat(n int, e Event) []Event {
	out := make([]Event, n)
	for i := range out {
		out[i] = e
	}
	return out
}

func join(groups ...[]Event) []Event {
	var out []Event
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func healthyPeers(ttft int64) []Event {
	var out []Event
	for _, a := range []string{"a", "b", "c"} {
		out = append(out, repeat(50, ev(a, testModel, false, 200, "", ttft))...)
	}
	return out
}

func find(t *testing.T, accounts []Account, auth string) Account {
	t.Helper()
	for _, a := range accounts {
		if a.AuthIndex == auth {
			return a
		}
	}
	t.Fatalf("account %q not found", auth)
	return Account{}
}

func TestEvaluateFlagsThrottledAccount(t *testing.T) {
	events := join(
		repeat(2, ev("bad", testModel, false, 200, "", 10300)),
		repeat(4, ev("bad", testModel, true, 502, overloadedBody, 0)),
		healthyPeers(4000),
		[]Event{ev("a", testModel, true, 502, overloadedBody, 0)},
	)
	accounts := Evaluate(events)
	bad := find(t, accounts, "bad")
	if bad.Verdict != VerdictFailing || bad.VerdictModel != testModel {
		t.Fatalf("verdict = %q/%q", bad.Verdict, bad.VerdictModel)
	}
	m := bad.Models[0]
	if m.Requests != 6 || m.Failures != 4 || math.Abs(m.FailureRate-4.0/6.0) > 1e-9 {
		t.Fatalf("model = %+v", m)
	}
	if m.PeerCount != 3 || m.PeerMedianFailureRate != 0 {
		t.Fatalf("peers = %d / %v", m.PeerCount, m.PeerMedianFailureRate)
	}
	if len(m.ErrorCodes) == 0 || m.ErrorCodes[0] != (ErrorCode{"server_is_overloaded", 4, true}) {
		t.Fatalf("error codes = %+v", m.ErrorCodes)
	}
	for _, p := range []string{"a", "b", "c"} {
		if v := find(t, accounts, p).Verdict; v != VerdictOK {
			t.Fatalf("peer %s verdict = %q", p, v)
		}
	}
}

func TestEvaluateSmallSampleNotFlagged(t *testing.T) {
	events := join(
		[]Event{ev("bad", testModel, false, 200, "", 4000), ev("bad", testModel, true, 502, overloadedBody, 0)},
		healthyPeers(4000),
	)
	if v := find(t, Evaluate(events), "bad").Verdict; v != VerdictOK {
		t.Fatalf("verdict = %q", v)
	}
}

func TestEvaluateModelWideIncidentNotFlagged(t *testing.T) {
	var events []Event
	for _, a := range []string{"a", "b", "c", "d"} {
		events = append(events, repeat(5, ev(a, testModel, false, 200, "", 4000))...)
		events = append(events, repeat(5, ev(a, testModel, true, 502, overloadedBody, 0))...)
	}
	for _, acc := range Evaluate(events) {
		if acc.Verdict != VerdictOK {
			t.Fatalf("%s verdict = %q", acc.AuthIndex, acc.Verdict)
		}
	}
}

func TestEvaluateNoPeersNotFlagged(t *testing.T) {
	events := join(
		repeat(2, ev("solo", testModel, false, 200, "", 4000)),
		repeat(8, ev("solo", testModel, true, 502, overloadedBody, 0)),
	)
	solo := find(t, Evaluate(events), "solo")
	if solo.Verdict != VerdictOK || solo.Models[0].PeerCount != 0 {
		t.Fatalf("solo = %+v", solo)
	}
}

func TestEvaluatePeersSplitByAuthType(t *testing.T) {
	peers := healthyPeers(4000)
	for i := range peers {
		peers[i].AuthType = "apikey"
	}
	events := join(
		repeat(2, ev("bad", testModel, false, 200, "", 10300)),
		repeat(4, ev("bad", testModel, true, 502, overloadedBody, 0)),
		peers,
	)
	bad := find(t, Evaluate(events), "bad")
	if bad.Verdict != VerdictOK || bad.Models[0].PeerCount != 0 {
		t.Fatalf("bad = %+v", bad)
	}
}

func TestEvaluateSlow(t *testing.T) {
	peers := func() []Event {
		var out []Event
		for _, a := range []string{"a", "b", "c"} {
			out = append(out, repeat(20, ev(a, testModel, false, 200, "", 3000))...)
		}
		return out
	}
	cases := []struct {
		name string
		n    int
		ttft int64
		want string
	}{
		{"slow", 5, 9000, VerdictSlow},
		{"too few samples", 2, 9000, VerdictOK},
		{"ratio below 2", 5, 4500, VerdictOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := join(repeat(tc.n, ev("bad", testModel, false, 200, "", tc.ttft)), peers())
			bad := find(t, Evaluate(events), "bad")
			if bad.Verdict != tc.want {
				t.Fatalf("verdict = %q, want %q", bad.Verdict, tc.want)
			}
			if tc.want == VerdictSlow && (bad.VerdictModel != testModel || bad.Models[0].PeerMedianTTFTMS != 3000) {
				t.Fatalf("bad = %+v", bad)
			}
		})
	}
}

func TestEvaluateSlowRequiresAbsoluteGap(t *testing.T) {
	var events []Event
	events = append(events, repeat(5, ev("bad", testModel, false, 200, "", 1500))...)
	for _, a := range []string{"a", "b"} {
		events = append(events, repeat(20, ev(a, testModel, false, 200, "", 500))...)
	}
	if v := find(t, Evaluate(events), "bad").Verdict; v != VerdictOK {
		t.Fatalf("verdict = %q", v)
	}
}

func TestEvaluateExcludedFailuresNotCounted(t *testing.T) {
	events := join(repeat(6, ev("bad", testModel, true, 429, quotaBody, 0)), healthyPeers(4000))
	bad := find(t, Evaluate(events), "bad")
	m := bad.Models[0]
	if m.Requests != 0 || m.Failures != 0 || bad.Verdict != VerdictOK {
		t.Fatalf("bad = %+v", bad)
	}
	if len(m.ErrorCodes) != 1 || m.ErrorCodes[0] != (ErrorCode{"usage_limit_reached", 6, false}) {
		t.Fatalf("error codes = %+v", m.ErrorCodes)
	}
}

func TestEvaluateMergesReasoningSuffix(t *testing.T) {
	events := []Event{
		ev("a", testModel+"(high)", false, 200, "", 1000),
		ev("a", testModel, false, 200, "", 1000),
	}
	accounts := Evaluate(events)
	if len(accounts) != 1 || len(accounts[0].Models) != 1 {
		t.Fatalf("accounts = %+v", accounts)
	}
	if m := accounts[0].Models[0]; m.Model != testModel || m.Requests != 2 {
		t.Fatalf("model = %+v", m)
	}
}

func TestEvaluateSkipsEmptyAuthIndex(t *testing.T) {
	events := join(
		repeat(20, ev("", testModel, true, 502, overloadedBody, 0)),
		repeat(2, ev("bad", testModel, false, 200, "", 4000)),
		repeat(4, ev("bad", testModel, true, 502, overloadedBody, 0)),
	)
	accounts := Evaluate(events)
	if len(accounts) != 1 || accounts[0].AuthIndex != "bad" {
		t.Fatalf("accounts = %+v", accounts)
	}
	if m := accounts[0].Models[0]; m.PeerCount != 0 || accounts[0].Verdict != VerdictOK {
		t.Fatalf("model = %+v", m)
	}
}

func TestEvaluateIgnoresZeroTTFT(t *testing.T) {
	events := join(
		repeat(4, ev("a", testModel, false, 200, "", 0)),
		repeat(2, ev("a", testModel, false, 200, "", 3000)),
	)
	m := Evaluate(events)[0].Models[0]
	if m.Requests != 6 || m.TTFTSamples != 2 || m.MedianTTFTMS != 3000 {
		t.Fatalf("model = %+v", m)
	}
}

func TestEvaluateTopThreeErrorCodes(t *testing.T) {
	var events []Event
	for i, code := range []string{"e", "d", "c", "b", "a"} {
		body := `{"error":{"code":"` + code + `"}}`
		events = append(events, repeat(1+i/2, ev("a", testModel, true, 500, body, 0))...)
	}
	// counts: e=1 d=1 c=2 b=2 a=3
	codes := Evaluate(events)[0].Models[0].ErrorCodes
	want := []ErrorCode{{"a", 3, true}, {"b", 2, true}, {"c", 2, true}}
	if len(codes) != len(want) {
		t.Fatalf("codes = %+v", codes)
	}
	for i := range want {
		if codes[i] != want[i] {
			t.Fatalf("codes = %+v, want %+v", codes, want)
		}
	}
}

func TestEvaluateOrdering(t *testing.T) {
	events := join(
		repeat(3, ev("z", "m1", false, 200, "", 100)),
		repeat(8, ev("z", "m2", false, 200, "", 100)),
		repeat(2, ev("a", "m1", false, 200, "", 100)),
	)
	accounts := Evaluate(events)
	if accounts[0].AuthIndex != "a" || accounts[1].AuthIndex != "z" {
		t.Fatalf("accounts order = %+v", accounts)
	}
	if accounts[1].Models[0].Model != "m2" {
		t.Fatalf("models order = %+v", accounts[1].Models)
	}
}

func peersFor(model string, ttft int64) []Event {
	var out []Event
	for _, a := range []string{"a", "b", "c"} {
		out = append(out, repeat(50, ev(a, model, false, 200, "", ttft))...)
	}
	return out
}

func TestEvaluateFailingAndSlowIsFailing(t *testing.T) {
	events := join(
		repeat(3, ev("bad", testModel, false, 200, "", 9000)),
		repeat(4, ev("bad", testModel, true, 502, overloadedBody, 0)),
		healthyPeers(3000),
	)
	bad := find(t, Evaluate(events), "bad")
	if bad.Verdict != VerdictFailing || bad.Models[0].Verdict != VerdictFailing {
		t.Fatalf("bad = %+v", bad)
	}
}

func TestEvaluateVerdictModelHigherFailureRate(t *testing.T) {
	events := join(
		repeat(6, ev("bad", "m1", false, 200, "", 0)),
		repeat(4, ev("bad", "m1", true, 502, overloadedBody, 0)),
		repeat(2, ev("bad", "m2", false, 200, "", 0)),
		repeat(8, ev("bad", "m2", true, 502, overloadedBody, 0)),
		peersFor("m1", 100),
		peersFor("m2", 100),
	)
	bad := find(t, Evaluate(events), "bad")
	if bad.Verdict != VerdictFailing || bad.VerdictModel != "m2" {
		t.Fatalf("bad = %+v", bad)
	}
}

func TestEvaluateVerdictModelHigherTTFTRatio(t *testing.T) {
	events := join(
		repeat(10, ev("bad", "m1", false, 200, "", 9000)),
		repeat(4, ev("bad", "m2", false, 200, "", 15000)),
		peersFor("m1", 3000),
		peersFor("m2", 3000),
	)
	bad := find(t, Evaluate(events), "bad")
	if bad.Verdict != VerdictSlow || bad.VerdictModel != "m2" {
		t.Fatalf("bad = %+v", bad)
	}
}
