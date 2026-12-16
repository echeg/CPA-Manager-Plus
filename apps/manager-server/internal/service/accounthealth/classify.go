package accounthealth

import (
	"encoding/json"
	"fmt"
	"strings"
)

type failureBody struct {
	Error struct {
		Code string `json:"code"`
		Type string `json:"type"`
	} `json:"error"`
}

func isQuotaExhausted(value string) bool {
	switch value {
	case "usage_limit_reached", "insufficient_quota",
		"subscription_sharing_usage_limit_exceeded", "credit_balance_exhausted":
		return true
	}
	return false
}

// Classify returns the display code of a failed event and whether it counts.
func Classify(statusCode int, headerErrorCode, failBody string) (code string, counted bool) {
	var body failureBody
	// Bodies are often not JSON (plain errors, HTML); a parse failure just
	// leaves the fields empty.
	_ = json.Unmarshal([]byte(failBody), &body)

	header := strings.TrimSpace(headerErrorCode)
	bodyCode := strings.TrimSpace(body.Error.Code)
	bodyType := strings.TrimSpace(body.Error.Type)

	// header_error_code is a coarse label ("retry_after", a bypass value), so
	// it only shows when the body carries no real upstream code.
	for _, candidate := range []string{bodyCode, bodyType, header} {
		if candidate != "" {
			code = candidate
			break
		}
	}
	if code == "" {
		code = fmt.Sprintf("http_%d", statusCode)
	}

	switch {
	case statusCode == 499, strings.Contains(failBody, "context canceled"):
		return code, false
	case isQuotaExhausted(header), isQuotaExhausted(bodyCode), isQuotaExhausted(bodyType):
		return code, false
	case statusCode >= 400 && statusCode < 500 && statusCode != 408 && statusCode != 429:
		return code, false
	}
	return code, true
}
