package cpa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type UsageConfig struct {
	UsageStatisticsEnabled          bool `json:"usageStatisticsEnabled"`
	RedisUsageQueueRetentionSeconds int  `json:"redisUsageQueueRetentionSeconds"`
	RetentionSourceDefault          bool `json:"retentionSourceDefault"`
}

type ManagementConfig struct {
	UsageConfig
	ProxyURL string `json:"proxyUrl,omitempty"`
}

func ValidateManagementAPI(ctx context.Context, baseURL string, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, NormalizeBaseURL(baseURL)+"/v0/management/config", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	return errors.New("management API validation failed: " + res.Status)
}

func FetchUsageConfig(ctx context.Context, baseURL string, key string) (UsageConfig, error) {
	cfg, err := FetchManagementConfig(ctx, baseURL, key)
	if err != nil {
		return UsageConfig{}, err
	}
	return cfg.UsageConfig, nil
}

func FetchManagementConfig(ctx context.Context, baseURL string, key string) (ManagementConfig, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, NormalizeBaseURL(baseURL)+"/v0/management/config", nil)
	if err != nil {
		return ManagementConfig{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return ManagementConfig{}, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return ManagementConfig{}, errors.New("management API config request failed: " + res.Status)
	}

	var raw map[string]any
	if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
		return ManagementConfig{}, err
	}
	usageEnabled := readBoolField(raw, "usage-statistics-enabled", "usageStatisticsEnabled")
	retention, hasRetention := readIntField(raw, "redis-usage-queue-retention-seconds", "redisUsageQueueRetentionSeconds")
	if !hasRetention {
		retention = 60
	}
	return ManagementConfig{
		UsageConfig: UsageConfig{
			UsageStatisticsEnabled:          usageEnabled,
			RedisUsageQueueRetentionSeconds: retention,
			RetentionSourceDefault:          !hasRetention,
		},
		ProxyURL: readStringField(raw, "proxy-url", "proxyUrl", "proxy_url"),
	}, nil
}

func SetUsageStatisticsEnabled(ctx context.Context, baseURL string, key string, enabled bool) error {
	payload := map[string]bool{"value": enabled}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPut,
		NormalizeBaseURL(baseURL)+"/v0/management/usage-statistics-enabled",
		strings.NewReader(string(data)),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	return errors.New("enable CPA usage statistics failed: " + res.Status)
}

func ValidateCollectorConfig(ctx context.Context, baseURL string, key string, pollIntervalMS int) error {
	usageCfg, err := FetchUsageConfig(ctx, baseURL, key)
	if err != nil {
		return err
	}
	retentionMS := usageCfg.RedisUsageQueueRetentionSeconds * 1000
	if retentionMS <= 0 {
		return errors.New("CPA redis-usage-queue-retention-seconds must be greater than 0")
	}
	if pollIntervalMS > retentionMS {
		return fmt.Errorf(
			"pollIntervalMs must be less than or equal to CPA redis-usage-queue-retention-seconds (%d seconds)",
			usageCfg.RedisUsageQueueRetentionSeconds,
		)
	}
	return nil
}

func NormalizeBaseURL(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	value = strings.TrimRight(value, "/")
	value = strings.TrimSuffix(value, "/v0/management")
	value = strings.TrimSuffix(value, "/v0")
	return value
}

func readBoolField(raw map[string]any, keys ...string) bool {
	for _, key := range keys {
		value, ok := raw[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case bool:
			return typed
		case string:
			normalized := strings.ToLower(strings.TrimSpace(typed))
			return normalized == "1" || normalized == "true" || normalized == "yes" || normalized == "on"
		}
	}
	return false
}

func readIntField(raw map[string]any, keys ...string) (int, bool) {
	for _, key := range keys {
		value, ok := raw[key]
		if !ok || value == nil {
			continue
		}
		switch typed := value.(type) {
		case float64:
			return int(typed), true
		case int:
			return typed, true
		case json.Number:
			parsed, err := strconv.Atoi(typed.String())
			return parsed, err == nil
		case string:
			parsed, err := strconv.Atoi(strings.TrimSpace(typed))
			return parsed, err == nil
		}
	}
	return 0, false
}

func readStringField(raw map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := raw[key]
		if !ok || value == nil {
			continue
		}
		return strings.TrimSpace(fmt.Sprint(value))
	}
	return ""
}

func FetchAPIKeys(ctx context.Context, baseURL string, managementKey string) ([]string, error) {
	res, err := requestAPIKeys(ctx, baseURL, managementKey, false)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	var payload struct {
		APIKeys []string `json:"api-keys"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		return nil, err
	}
	return uniqueTrimmedKeys(payload.APIKeys), nil
}

// maxClientKeysBody bounds the api-keys answer read by FetchClientKeys.
const maxClientKeysBody = 8 << 20

// errAPIKeysRedirected fails a strict api-keys read that met a redirect.
var errAPIKeysRedirected = errors.New("management API api-keys request was redirected")

// FetchClientKeys reads the configured client keys like FetchAPIKeys, but
// strictly: the answer must be exactly one JSON object whose "api-keys" member
// is present, not null, and an array of strings. Anything else is an error, so
// a caller never mistakes a broken answer for "no keys configured". An
// explicit empty array returns an empty slice. A redirect is refused before it
// is followed, so the Management Key goes to no other address and no other
// server's answer is read as the key list. Errors never carry key text.
func FetchClientKeys(ctx context.Context, baseURL string, managementKey string) ([]string, error) {
	res, err := requestAPIKeys(ctx, baseURL, managementKey, true)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxClientKeysBody+1))
	if err != nil {
		return nil, fmt.Errorf("read management API api-keys answer: %w", err)
	}
	if len(body) > maxClientKeysBody {
		return nil, errors.New("management API api-keys answer is too large")
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	var members map[string]json.RawMessage
	if err := decoder.Decode(&members); err != nil {
		return nil, errors.New("management API api-keys answer is not a JSON object")
	}
	if members == nil {
		return nil, errors.New("management API api-keys answer is not a JSON object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("management API api-keys answer has trailing data")
	}
	raw, ok := members["api-keys"]
	if !ok {
		return nil, errors.New("management API api-keys answer has no api-keys member")
	}
	var values []*string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errors.New("management API api-keys member is not an array of strings")
	}
	if values == nil {
		return nil, errors.New("management API api-keys member is null")
	}
	keys := make([]string, 0, len(values))
	for _, value := range values {
		if value == nil {
			return nil, errors.New("management API api-keys member has a non-string element")
		}
		keys = append(keys, *value)
	}
	return uniqueTrimmedKeys(keys), nil
}

// requestAPIKeys sends GET /v0/management/api-keys and returns the response
// of a 2xx answer; the caller closes its body. With refuseRedirects a redirect
// fails the request instead of being followed.
func requestAPIKeys(ctx context.Context, baseURL string, managementKey string, refuseRedirects bool) (*http.Response, error) {
	normalizedURL := NormalizeBaseURL(baseURL)
	if normalizedURL == "" {
		return nil, errors.New("CPA base URL cannot be empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, normalizedURL+"/v0/management/api-keys", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(managementKey))
	client := &http.Client{Timeout: 30 * time.Second}
	if refuseRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return errAPIKeysRedirected }
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, fmt.Errorf("management API api-keys request failed: %s", res.Status)
	}
	return res, nil
}

// uniqueTrimmedKeys trims every key, drops empty ones and removes duplicates,
// keeping the first occurrence order.
func uniqueTrimmedKeys(rawKeys []string) []string {
	keys := make([]string, 0, len(rawKeys))
	seen := make(map[string]struct{}, len(rawKeys))
	for _, rawKey := range rawKeys {
		trimmed := strings.TrimSpace(rawKey)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		keys = append(keys, trimmed)
	}
	return keys
}

func FetchModels(ctx context.Context, baseURL string, apiKey string) ([]string, error) {
	normalizedURL := NormalizeBaseURL(baseURL)
	if normalizedURL == "" {
		return nil, errors.New("CPA base URL cannot be empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, normalizedURL+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	trimmedKey := strings.TrimSpace(apiKey)
	if trimmedKey != "" {
		req.Header.Set("Authorization", "Bearer "+trimmedKey)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("runtime models request failed: %s", res.Status)
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(payload.Data))
	models := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		trimmedID := strings.TrimSpace(item.ID)
		if trimmedID == "" {
			continue
		}
		if _, exists := seen[trimmedID]; exists {
			continue
		}
		seen[trimmedID] = struct{}{}
		models = append(models, trimmedID)
	}
	sort.Strings(models)
	return models, nil
}
