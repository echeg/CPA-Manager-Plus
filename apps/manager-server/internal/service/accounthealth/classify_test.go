package accounthealth

import "testing"

func TestClassify(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		header      string
		body        string
		wantCode    string
		wantCounted bool
	}{
		{"overloaded", 502, "", `{"error":{"code":"server_is_overloaded","type":"service_unavailable_error"}}`, "server_is_overloaded", true},
		{"usage limit type", 429, "", `{"error":{"type":"usage_limit_reached"}}`, "usage_limit_reached", false},
		{"insufficient quota type", 429, "", `{"error":{"type":"insufficient_quota"}}`, "insufficient_quota", false},
		{"sharing limit code", 429, "", `{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}`, "subscription_sharing_usage_limit_exceeded", false},
		{"credit exhausted type", 402, "", `{"error":{"type":"credit_balance_exhausted"}}`, "credit_balance_exhausted", false},
		{"quota in type behind code", 429, "", `{"error":{"code":"x","type":"usage_limit_reached"}}`, "x", false},
		{"rate limit counted", 429, "rate_limit", `{"error":{"type":"rate_limit_error"}}`, "rate_limit_error", true},
		{"body code beats retry_after header", 503, "retry_after", `{"error":{"code":"server_is_overloaded","type":"service_unavailable_error"}}`, "server_is_overloaded", true},
		{"header only retry_after", 429, "retry_after", "", "retry_after", true},
		{"header trimmed", 500, "  boom ", "", "boom", true},
		{"cyber policy", 400, "", `{"error":{"code":"cyber_policy"}}`, "cyber_policy", false},
		{"404", 404, "", "", "http_404", false},
		{"408 counted", 408, "", "stream error: stream disconnected", "http_408", true},
		{"canceled", 499, "", "context canceled", "http_499", false},
		{"canceled in 500", 500, "", "context canceled", "http_500", false},
		{"eof", 500, "", `Post "https://chatgpt.com/backend-api/codex/responses": EOF`, "http_500", true},
		{"html", 520, "", "<html>oops</html>", "http_520", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, counted := Classify(tc.status, tc.header, tc.body)
			if code != tc.wantCode || counted != tc.wantCounted {
				t.Fatalf("Classify() = (%q, %v), want (%q, %v)", code, counted, tc.wantCode, tc.wantCounted)
			}
		})
	}
}
