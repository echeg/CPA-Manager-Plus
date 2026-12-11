// Package alerting watches subscription health, pool capacity, the weekly
// quota forecast and API-key fallback, and sends transitions to a notifier.
package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// DefaultCPATimeout bounds one CPA management request.
	DefaultCPATimeout = 10 * time.Second

	credentialsPath     = "/v8/management/credentials"
	routingProfilesPath = "/v8/management/routing/profiles"

	defaultMaxCPAResponseBytes int64 = 16 * 1024 * 1024
	// maxDrainedErrorBody is read and discarded from a non-2xx response so the
	// connection can be reused. It is never kept or surfaced.
	maxDrainedErrorBody int64 = 64 * 1024

	claudeWeeklyUtilizationSignal = "anthropic-ratelimit-unified-7d-utilization"
	claudeWeeklyResetSignal       = "anthropic-ratelimit-unified-7d-reset"

	// minCodexWeeklyWindowMinutes keeps the 5-hour Codex window out of the
	// weekly forecast when the weekly headers are missing or invalid.
	minCodexWeeklyWindowMinutes = 24 * 60
)

// Provider names the alerting package reasons about.
const (
	ProviderClaude = "claude"
	ProviderCodex  = "codex"
)

// Auth types, matching usage.Event.AuthType.
const (
	AuthTypeOAuth  = "oauth"
	AuthTypeAPIKey = "apikey"
)

// CPA error reasons. They are the only free text a CPAError carries.
const (
	CPAErrorRequest     = "request failed"
	CPAErrorTimeout     = "timeout"
	CPAErrorStatus      = "unexpected status"
	CPAErrorTooLarge    = "response too large"
	CPAErrorInvalidJSON = "invalid JSON"
)

// CPAError describes a failed CPA management request. It carries only the
// method, the path, the status code and a fixed reason: never the response
// body, the request URL or the management key.
type CPAError struct {
	Method     string
	Path       string
	StatusCode int
	Reason     string
	cause      error
}

func (e *CPAError) Error() string {
	if e == nil {
		return "CPA request failed"
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("%s %s: %s", e.Method, e.Path, e.Reason)
}

// Unwrap exposes the cause for errors.Is checks such as
// context.DeadlineExceeded. Error never prints it.
func (e *CPAError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// WeeklyWindow is the weekly quota window of one credential. Known is false
// when the signals are missing or unparseable; UsedPercent is then meaningless.
type WeeklyWindow struct {
	Known       bool
	UsedPercent float64
	// ResetAt is zero when the reset time is unknown.
	ResetAt time.Time
}

// CredentialState is one credential from GET /v8/management/credentials.
type CredentialState struct {
	Provider     string
	AuthIndex    string
	AuthType     string
	Label        string
	Account      string
	Status       string
	Disabled     bool
	Unavailable  bool
	QuotaBlocked bool
	// RequiresSignIn is set once upstream rejected the refresh token.
	RequiresSignIn bool
	// StatusMessage is CPA's reason for the status, such as "unauthorized".
	StatusMessage  string
	NextRetryAfter time.Time
	ObservedAt     time.Time
	Weekly         WeeklyWindow
	// PlanType is the raw Codex plan from X-Codex-Plan-Type; empty for Claude.
	PlanType string
}

// cpaTOSViolationStatus is the status message of a credential CPA disabled
// itself after a 403 ToS suspension (CPA fork conductor_cooldown.go).
const cpaTOSViolationStatus = "tos_violation"

// cpaAuthFailureStatuses are the status messages CPA sets when upstream
// rejects a credential with 401, 402 or 403, or rejects its refresh grant; CPA
// then keeps the credential out of rotation for 30 minutes (CPA fork
// conductor_cooldown.go applyAuthFailureState).
var cpaAuthFailureStatuses = map[string]bool{
	"unauthorized":     true,
	"invalid_grant":    true,
	"payment_required": true,
}

// IsSubscription reports whether the credential is a Claude or Codex OAuth
// subscription.
func (c CredentialState) IsSubscription() bool {
	return c.AuthType == AuthTypeOAuth && (c.Provider == ProviderClaude || c.Provider == ProviderCodex)
}

// AuthFailure reports whether CPA took this subscription out of rotation
// because upstream rejected it, and returns CPA's status for the alert text.
// CPA then routes no more requests to it, so few usage events follow:
//   - a refresh token that needs a new sign-in, once CPA stopped using the
//     credential (an access token that still works keeps it in rotation);
//   - a 401, 402 or 403 cooldown;
//   - a ToS suspension, which CPA marks disabled.
//
// A quota block, a transient error and a credential disabled in CPA by hand
// are not auth failures.
func (c CredentialState) AuthFailure() (string, bool) {
	if !c.IsSubscription() {
		return "", false
	}
	status := strings.TrimSpace(c.StatusMessage)
	normalized := strings.ToLower(status)
	if c.Disabled {
		return status, normalized == cpaTOSViolationStatus
	}
	if !c.Unavailable || c.QuotaBlocked {
		return "", false
	}
	if c.RequiresSignIn || cpaAuthFailureStatuses[normalized] || strings.HasPrefix(normalized, "unauthorized") {
		if status == "" {
			status = "sign-in required"
		}
		return status, true
	}
	return "", false
}

// ProviderRouting is the routing policy of one provider inside a profile.
type ProviderRouting struct {
	Disabled       bool
	Mode           string
	APICredential  string
	FallbackTarget string
}

// RoutingProfile holds the per-provider policy of a profile, keyed by provider.
type RoutingProfile struct {
	Providers map[string]ProviderRouting
}

// KeyRoutingProfile is a client-key profile. The raw client key is never kept:
// KeyHash is usage.HashAPIKey of it, the same form as usage.Event.APIKeyHash.
type KeyRoutingProfile struct {
	KeyHash string
	Profile RoutingProfile
}

// APICredential is a Claude or Codex API-key credential a profile can name.
type APICredential struct {
	AuthIndex string
	Label     string
	Disabled  bool
}

// RoutingState is the parsed GET /v8/management/routing/profiles response.
type RoutingState struct {
	// Unsupported is CPA's "supported": false, sent while Home or a
	// scheduler plugin routes requests: no profile fallback applies then. A
	// response without the field counts as supported.
	Unsupported    bool
	Shared         RoutingProfile
	KeyProfiles    []KeyRoutingProfile
	APICredentials map[string][]APICredential
}

// ProfileForKeyHash returns the key profile whose hash matches keyHash, or the
// shared profile. A key profile replaces the shared profile completely. Hashes
// are compared case-insensitively because a stored 64-char hex hash keeps its
// original case.
func (r RoutingState) ProfileForKeyHash(keyHash string) RoutingProfile {
	keyHash = strings.TrimSpace(keyHash)
	if keyHash != "" {
		for _, profile := range r.KeyProfiles {
			if strings.EqualFold(profile.KeyHash, keyHash) {
				return profile.Profile
			}
		}
	}
	return r.Shared
}

// CPAClient reads the CPA management endpoints the alerting service polls.
type CPAClient struct {
	httpClient       *http.Client
	maxResponseBytes int64
}

// NewCPAClient builds a client. A nil httpClient gets its own client with a
// DefaultCPATimeout timeout; TLS verification is never skipped.
func NewCPAClient(httpClient *http.Client) *CPAClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultCPATimeout}
	}
	return &CPAClient{httpClient: httpClient, maxResponseBytes: defaultMaxCPAResponseBytes}
}

// FetchCredentials returns every credential CPA lists.
func (c *CPAClient) FetchCredentials(ctx context.Context, baseURL string, managementKey string) ([]CredentialState, error) {
	body, err := c.get(ctx, baseURL, managementKey, credentialsPath)
	if err != nil {
		return nil, err
	}
	credentials, err := parseCredentials(body)
	if err != nil {
		return nil, &CPAError{Method: http.MethodGet, Path: credentialsPath, Reason: CPAErrorInvalidJSON, cause: err}
	}
	return credentials, nil
}

// FetchRouting returns the routing profiles with client keys already hashed.
func (c *CPAClient) FetchRouting(ctx context.Context, baseURL string, managementKey string) (RoutingState, error) {
	body, err := c.get(ctx, baseURL, managementKey, routingProfilesPath)
	if err != nil {
		return RoutingState{}, err
	}
	routing, err := parseRouting(body)
	if err != nil {
		return RoutingState{}, &CPAError{Method: http.MethodGet, Path: routingProfilesPath, Reason: CPAErrorInvalidJSON, cause: err}
	}
	return routing, nil
}

func (c *CPAClient) get(ctx context.Context, baseURL string, managementKey string, path string) ([]byte, error) {
	fail := func(reason string, status int, cause error) error {
		return &CPAError{Method: http.MethodGet, Path: path, StatusCode: status, Reason: reason, cause: cause}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cpa.NormalizeBaseURL(baseURL)+path, nil)
	if err != nil {
		return nil, fail(CPAErrorRequest, 0, nil)
	}
	req.Header.Set("Authorization", "Bearer "+managementKey)
	req.Header.Set("Accept", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fail(transportReason(err), 0, unwrapTransportCause(err))
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxDrainedErrorBody))
		return nil, fail(CPAErrorStatus, res.StatusCode, nil)
	}
	limit := c.maxResponseBytes
	if limit <= 0 {
		limit = defaultMaxCPAResponseBytes
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fail(transportReason(err), 0, unwrapTransportCause(err))
	}
	if int64(len(body)) > limit {
		return nil, fail(CPAErrorTooLarge, 0, nil)
	}
	return body, nil
}

func transportReason(err error) string {
	var timeout interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return CPAErrorTimeout
	}
	return CPAErrorRequest
}

// unwrapTransportCause keeps only well-known sentinel causes. A *url.Error
// would carry the request URL, so it is not kept.
func unwrapTransportCause(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return context.Canceled
	default:
		return nil
	}
}

func parseCredentials(body []byte) ([]CredentialState, error) {
	var envelope struct {
		Files *[]json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, errors.New("credentials response is not a JSON object")
	}
	// Without the list the answer says nothing about the credentials; read
	// as an empty pool it would resolve every down and capacity alert.
	if envelope.Files == nil {
		return nil, errors.New("credentials response has no files list")
	}
	credentials := make([]CredentialState, 0, len(*envelope.Files))
	for _, raw := range *envelope.Files {
		// An entry that is not an object says nothing about its credential;
		// skipped, the poll would prune it from the down state and the
		// capacity count as if it were gone.
		var entry map[string]any
		if err := json.Unmarshal(raw, &entry); err != nil || entry == nil {
			return nil, errors.New("credentials response has a malformed files entry")
		}
		// CPA's auth manager lists every credential with its auth_index.
		// While the manager is unavailable CPA answers 200 with the auth
		// files on disk instead, without auth_index, account_type or state:
		// read as the pool, it would match no credential and resolve their
		// down and capacity alerts.
		if _, ok := entry["auth_index"].(string); !ok {
			return nil, errors.New("credentials response has an entry without auth_index")
		}
		credentials = append(credentials, parseCredential(entry))
	}
	return credentials, nil
}

func parseCredential(entry map[string]any) CredentialState {
	provider := strings.ToLower(firstString(entry, "provider", "type"))
	credential := CredentialState{
		Provider:       provider,
		AuthIndex:      firstString(entry, "auth_index"),
		AuthType:       normalizeAuthType(firstString(entry, "account_type")),
		Label:          firstString(entry, "label"),
		Status:         strings.ToLower(firstString(entry, "status")),
		Disabled:       boolField(entry, "disabled"),
		Unavailable:    boolField(entry, "unavailable"),
		QuotaBlocked:   boolField(entry, "quota_blocked"),
		RequiresSignIn: boolField(entry, "requires_sign_in"),
		StatusMessage:  firstString(entry, "status_message"),
		NextRetryAfter: timeField(entry, "next_retry_after"),
	}
	// "account" holds the raw API key for api_key credentials, so only the
	// e-mail is used as the account name.
	credential.Account = firstString(entry, "email")
	if credential.Label == "" {
		credential.Label = credential.Account
	}
	quota, _ := entry["quota"].(map[string]any)
	if quota == nil {
		return credential
	}
	credential.ObservedAt = timeField(quota, "observed_at")
	signals := signalMap(quota["signals"])
	switch provider {
	case ProviderClaude:
		credential.Weekly = parseClaudeWeekly(signals)
	case ProviderCodex:
		credential.Weekly, credential.PlanType = parseCodexWeekly(signals, credential.ObservedAt)
	}
	return credential
}

// parseClaudeWeekly reads the 7d utilization (a 0..1 fraction) and reset
// (unix seconds) signals, case-insensitively.
func parseClaudeWeekly(signals map[string]string) WeeklyWindow {
	utilization, ok := parseFiniteFloat(signals[claudeWeeklyUtilizationSignal])
	if !ok || utilization < 0 {
		return WeeklyWindow{}
	}
	window := WeeklyWindow{Known: true, UsedPercent: utilization * 100}
	if reset, ok := parseFiniteFloat(signals[claudeWeeklyResetSignal]); ok && reset > 0 {
		window.ResetAt = time.Unix(int64(reset), 0).UTC()
	}
	return window
}

// parseCodexWeekly picks the Codex window with the longest window minutes,
// which is the weekly one, and returns the raw plan type. A window shorter
// than a day is never taken for it.
func parseCodexWeekly(signals map[string]string, observedAt time.Time) (WeeklyWindow, string) {
	if len(signals) == 0 {
		return WeeklyWindow{}, ""
	}
	raw := make(map[string]any, len(signals))
	for key, value := range signals {
		raw[key] = value
	}
	metadata := usage.ParseResponseHeaderMetadata(raw, observedAt)
	if metadata == nil || metadata.Quota == nil {
		return WeeklyWindow{}, ""
	}
	quota := metadata.Quota
	var picked *usage.HeaderQuotaWindow
	for _, candidate := range []*usage.HeaderQuotaWindow{quota.Primary, quota.Secondary} {
		if candidate == nil || candidate.UsedPercent == nil || candidate.WindowMinutes == nil {
			continue
		}
		if !isFinite(*candidate.UsedPercent) || !isFinite(*candidate.WindowMinutes) || *candidate.WindowMinutes < minCodexWeeklyWindowMinutes {
			continue
		}
		if picked == nil || *candidate.WindowMinutes > *picked.WindowMinutes {
			picked = candidate
		}
	}
	if picked == nil {
		return WeeklyWindow{}, quota.PlanType
	}
	window := WeeklyWindow{Known: true, UsedPercent: *picked.UsedPercent}
	if picked.ResetAtMS > 0 {
		window.ResetAt = time.UnixMilli(picked.ResetAtMS).UTC()
	}
	return window, quota.PlanType
}

func parseRouting(body []byte) (RoutingState, error) {
	type rawProviderRouting struct {
		Disabled      bool   `json:"disabled"`
		Mode          string `json:"mode"`
		APICredential string `json:"api-credential"`
		Fallback      struct {
			Target string `json:"target"`
		} `json:"fallback"`
	}
	type rawProfile struct {
		Providers map[string]rawProviderRouting `json:"providers"`
	}
	type rawAPICredential struct {
		AuthIndex string `json:"auth_index"`
		Label     string `json:"label"`
		Disabled  bool   `json:"disabled"`
	}
	// raw holds the client keys only for the duration of this function.
	var raw struct {
		Supported *bool       `json:"supported"`
		Shared    *rawProfile `json:"shared"`
		Keys      []struct {
			Key     string     `json:"key"`
			Profile rawProfile `json:"profile"`
		} `json:"keys"`
		APICredentials map[string][]rawAPICredential `json:"api_credentials"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return RoutingState{}, errors.New("routing profiles response does not match the expected shape")
	}
	// CPA always sends the shared profile with its effective providers. An
	// answer without them says nothing about the routing; taken as empty
	// profiles it would hide every API-key fallback.
	if raw.Shared == nil || raw.Shared.Providers == nil {
		return RoutingState{}, errors.New("routing profiles response has no shared providers")
	}
	convert := func(profile rawProfile) RoutingProfile {
		out := RoutingProfile{Providers: make(map[string]ProviderRouting, len(profile.Providers))}
		for provider, routing := range profile.Providers {
			out.Providers[strings.ToLower(strings.TrimSpace(provider))] = ProviderRouting{
				Disabled:       routing.Disabled,
				Mode:           strings.ToLower(strings.TrimSpace(routing.Mode)),
				APICredential:  strings.TrimSpace(routing.APICredential),
				FallbackTarget: strings.ToLower(strings.TrimSpace(routing.Fallback.Target)),
			}
		}
		return out
	}
	state := RoutingState{
		Unsupported:    raw.Supported != nil && !*raw.Supported,
		Shared:         convert(*raw.Shared),
		KeyProfiles:    make([]KeyRoutingProfile, 0, len(raw.Keys)),
		APICredentials: make(map[string][]APICredential, len(raw.APICredentials)),
	}
	for i := range raw.Keys {
		hash := usage.HashAPIKey(raw.Keys[i].Key)
		raw.Keys[i].Key = ""
		if hash == "" {
			continue
		}
		state.KeyProfiles = append(state.KeyProfiles, KeyRoutingProfile{KeyHash: hash, Profile: convert(raw.Keys[i].Profile)})
	}
	for provider, credentials := range raw.APICredentials {
		provider = strings.ToLower(strings.TrimSpace(provider))
		list := make([]APICredential, 0, len(credentials))
		for _, credential := range credentials {
			list = append(list, APICredential{
				AuthIndex: strings.TrimSpace(credential.AuthIndex),
				Label:     strings.TrimSpace(credential.Label),
				Disabled:  credential.Disabled,
			})
		}
		state.APICredentials[provider] = list
	}
	return state, nil
}

func normalizeAuthType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "oauth":
		return AuthTypeOAuth
	case "api_key", "api-key", "apikey":
		return AuthTypeAPIKey
	default:
		return ""
	}
}

// signalMap lower-cases signal names so lookups are case-insensitive.
func signalMap(raw any) map[string]string {
	record, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	signals := make(map[string]string, len(record))
	for key, value := range record {
		var text string
		switch typed := value.(type) {
		case string:
			text = typed
		case float64:
			text = strconv.FormatFloat(typed, 'f', -1, 64)
		default:
			continue
		}
		signals[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(text)
	}
	return signals
}

func firstString(entry map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := entry[key].(string); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func boolField(entry map[string]any, key string) bool {
	value, _ := entry[key].(bool)
	return value
}

func timeField(entry map[string]any, key string) time.Time {
	value, ok := entry[key].(string)
	if !ok {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil || parsed.Year() <= 1 {
		return time.Time{}
	}
	return parsed.UTC()
}

func parseFiniteFloat(value string) (float64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || !isFinite(parsed) {
		return 0, false
	}
	return parsed, true
}

func isFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}
