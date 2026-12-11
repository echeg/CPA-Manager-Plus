package usageexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// receiverPath is the fixed path of the gateway-usage contract under the
	// configured base URL.
	receiverPath = "/api/service/gateway-usage"
	// defaultRequestTimeout bounds one attempt of one receiver request.
	defaultRequestTimeout = 60 * time.Second
	// maxRetries is how many times one request is repeated after a 429 or a
	// retryable 503 before the run fails.
	maxRetries = 5
	// maxRetryAfter caps a 429 wait; it is also the wait when the receiver
	// sends no usable Retry-After.
	maxRetryAfter = 60 * time.Second
	// minRetryAfter is the shortest 429 wait.
	minRetryAfter = time.Second
	// retryable503Delay is multiplied by (attempt + 1) for a retryable 503.
	retryable503Delay = 2 * time.Second
	// maxResponseBytes bounds how much of a receiver response is read. The
	// contract's answers are a few hundred bytes.
	maxResponseBytes = 64 << 10
	// maxErrorDetails is how many receiver `details` strings an error keeps.
	maxErrorDetails = 10
	// maxErrorTextBytes bounds an error text that is stored or logged.
	maxErrorTextBytes = 500
	// redactedMarker replaces the service key in every error text.
	redactedMarker = "[redacted]"
)

var (
	// ErrReceiverURLRequired rejects an empty receiver base URL.
	ErrReceiverURLRequired = errors.New("the receiver URL is required")
	// ErrReceiverURLInvalid rejects a receiver base URL that does not parse as
	// an absolute http(s) URL with a host.
	ErrReceiverURLInvalid = errors.New("the receiver URL is not a valid http(s) URL")
	// ErrReceiverURLInsecure rejects plain HTTP outside loopback: the service
	// key is sent to this address.
	ErrReceiverURLInsecure = errors.New("the receiver URL must use https unless it is a loopback address (the service key is sent to it)")
	// ErrReceiverURLUserinfo rejects credentials embedded in the URL.
	ErrReceiverURLUserinfo = errors.New("the receiver URL must not carry a user name or password")
	// ErrReceiverURLQuery rejects a query or a fragment in the base URL.
	ErrReceiverURLQuery = errors.New("the receiver URL must not carry a query or fragment")
	// ErrReceiverURLHost rejects a host outside the plain forms: an
	// internationalized name, one with other characters, or an IPv6 zone.
	ErrReceiverURLHost = errors.New("the receiver host must be a name of ASCII letters, digits, dots, dashes or underscores (an internationalized name in its xn-- form) or an IP address without a zone")
	// ErrInvalidSource rejects a source name outside the receiver's pattern.
	ErrInvalidSource = errors.New("the source must be 1 to 32 lowercase letters, digits or dashes, starting with a letter or digit")
	// ErrServiceKeyRequired rejects a client without a service key.
	ErrServiceKeyRequired = errors.New("the service key is required")

	// errRedirectRefused is returned by CheckRedirect: the service key must
	// only ever reach the origin it was saved for.
	errRedirectRefused = errors.New("redirects are refused")
)

var sourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// receiverNamePattern is the host name form a receiver URL may use. Lower
// casing it is its whole canonical form, so the panel, whose browser would
// map an internationalized or unusual host differently, predicts it exactly.
var receiverNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// validateSource checks a source name against the receiver's pattern.
func validateSource(source string) error {
	if !sourcePattern.MatchString(source) {
		return ErrInvalidSource
	}
	return nil
}

// normalizeReceiverBaseURL validates a receiver base URL and returns its
// canonical form: lowercase scheme and host, the port as a plain number and
// none when it is the default, trailing slashes trimmed. HTTPS is required
// except on localhost, 127.0.0.1 and [::1]; userinfo, a query and a fragment
// are refused. The host must be an ASCII name (receiverNamePattern) or an IP
// literal without a zone: Go's lower casing would turn a name such as
// İ.example into another host (i.example) than the one typed.
func normalizeReceiverBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ErrReceiverURLRequired
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", ErrReceiverURLInvalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", ErrReceiverURLInvalid
	}
	if u.User != nil {
		return "", ErrReceiverURLUserinfo
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", ErrReceiverURLQuery
	}
	host := u.Hostname()
	// net/url has already checked that a bracketed host is an IP address.
	if bracketed := strings.HasPrefix(u.Host, "["); (bracketed && strings.Contains(host, "%")) ||
		(!bracketed && !receiverNamePattern.MatchString(host)) {
		return "", ErrReceiverURLHost
	}
	host = strings.ToLower(host)
	if scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return "", ErrReceiverURLInsecure
	}
	port := u.Port()
	if port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", ErrReceiverURLInvalid
		}
		port = strconv.Itoa(n)
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	normalized := url.URL{Scheme: scheme, Host: host, Path: u.Path, RawPath: u.RawPath}
	return strings.TrimRight(normalized.String(), "/"), nil
}

// sanitizeError makes an error text safe to store or log: every occurrence of
// the service key (as given and trimmed) is replaced with [redacted] first,
// then the text is cut to a bounded length on a UTF-8 boundary. Redacting
// before cutting means a key that straddles the cut never leaks a prefix.
func sanitizeError(text, key string) string {
	for _, secret := range []string{key, strings.TrimSpace(key)} {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, redactedMarker)
		}
	}
	if len(text) <= maxErrorTextBytes {
		return text
	}
	cut := maxErrorTextBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

// ReceiverError is every error the receiver client returns. Its text is
// already sanitized; Status is the receiver's HTTP status when it answered.
type ReceiverError struct {
	Status int
	msg    string
	cause  error
}

func (e *ReceiverError) Error() string { return e.msg }

// Unwrap exposes only secret-free causes: context errors and the redirect
// refusal, so callers can tell a cancelled run apart.
func (e *ReceiverError) Unwrap() error { return e.cause }

// receiverState is the receiver's cursor for one source.
type receiverState struct {
	// LatestBucket is the newest bucket the receiver holds, nil when none.
	LatestBucket *string
}

// uploadResult is the receiver's answer to one accepted upload.
type uploadResult struct {
	RowsReceived int64
	RowsChanged  int64
}

// receiverClient talks to one receiver with one service key and source.
type receiverClient struct {
	baseURL    string
	serviceKey string
	source     string
	httpClient *http.Client
	// timeout bounds every attempt separately.
	timeout time.Duration
	// sleep waits between attempts and returns early with ctx.Err().
	sleep func(ctx context.Context, d time.Duration) error
	now   func() time.Time
}

// newReceiverClient validates the receiver settings and builds a client. The
// given http.Client is copied and its CheckRedirect replaced, so no redirect
// is ever followed whatever client is injected; nil means a default client.
func newReceiverClient(baseURL, serviceKey, source string, httpClient *http.Client) (*receiverClient, error) {
	normalized, err := normalizeReceiverBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(serviceKey) == "" {
		return nil, ErrServiceKeyRequired
	}
	if err := validateSource(source); err != nil {
		return nil, err
	}
	hc := http.Client{}
	if httpClient != nil {
		hc = *httpClient
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirectRefused }
	return &receiverClient{
		baseURL:    normalized,
		serviceKey: serviceKey,
		source:     source,
		httpClient: &hc,
		timeout:    defaultRequestTimeout,
		sleep:      sleepContext,
		now:        time.Now,
	}, nil
}

// sleepContext waits d or until ctx is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// retryAfter turns a Retry-After header (integer seconds or an HTTP date)
// into a wait clamped to 1..60 s; an absent or unparseable value waits 60 s.
func retryAfter(header string, now time.Time) time.Duration {
	value := strings.TrimSpace(header)
	if value == "" {
		return maxRetryAfter
	}
	var wait time.Duration
	if isDigits(value) {
		seconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || seconds > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	} else {
		return maxRetryAfter
	}
	return min(max(wait, minRetryAfter), maxRetryAfter)
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// fetchState reads the receiver's cursor for the client's source. The answer
// must echo the source and carry latestBucket as a string or an explicit
// null: anything else (an endpoint that is not the receiver, a changed
// contract) fails the run instead of being read as "no cursor yet".
func (c *receiverClient) fetchState(ctx context.Context) (receiverState, error) {
	target := c.baseURL + receiverPath + "?source=" + url.QueryEscape(c.source)
	data, err := c.call(ctx, http.MethodGet, target, nil, "state request")
	if err != nil {
		return receiverState{}, err
	}
	var body struct {
		Source       any
		LatestBucket json.RawMessage
	}
	if !decodeMembers(data, map[string]any{"source": &body.Source, "latestBucket": &body.LatestBucket}) {
		return receiverState{}, c.fail(0, nil, "receiver state request returned an unreadable body")
	}
	if source, ok := body.Source.(string); !ok || source != c.source {
		return receiverState{}, c.fail(0, nil, "receiver state request answered for another source")
	}
	var state receiverState
	switch {
	case len(body.LatestBucket) == 0:
		return receiverState{}, c.fail(0, nil, "receiver state request answered without latestBucket")
	case string(body.LatestBucket) == "null":
	default:
		var latest string
		if err := json.Unmarshal(body.LatestBucket, &latest); err != nil {
			return receiverState{}, c.fail(0, nil, "receiver state request answered a latestBucket that is neither an hour nor null")
		}
		state.LatestBucket = &latest
	}
	return state, nil
}

// errNothingToSend ends an upload whose request, prepared again for a retry,
// has nothing left to send.
var errNothingToSend = errors.New("nothing left to send")

// upload sends the request prepare builds and returns the receiver's counts.
// prepare runs before every attempt, so a retry that waits past an hour
// boundary sends only what the receiver still accepts then; when it reports
// nothing to send, upload sends nothing and returns zero counts. A 2xx answer
// counts only as the contract's acknowledgement of the request that attempt
// sent: `success: true`, the request's source, rowsReceived equal to the rows
// sent, rowsChanged no more than those and, for a request with a checkpoint,
// a latestBucket at or after it
// (the receiver moves its cursor to the checkpoint and never back). Anything
// else fails the run, so a wrong endpoint or an error answered with 200 never
// reads as a delivered upload, and a cursor that did not move is never
// reported as success.
func (c *receiverClient) upload(ctx context.Context, prepare func() (uploadRequest, bool)) (uploadResult, error) {
	var request uploadRequest
	data, err := c.call(ctx, http.MethodPost, c.baseURL+receiverPath, func() ([]byte, error) {
		var send bool
		if request, send = prepare(); !send {
			return nil, errNothingToSend
		}
		payload, err := json.Marshal(request)
		if err != nil {
			return nil, c.fail(0, nil, "encoding the upload failed: %v", err)
		}
		return payload, nil
	}, "upload")
	if errors.Is(err, errNothingToSend) {
		return uploadResult{}, nil
	}
	if err != nil {
		return uploadResult{}, err
	}
	var body struct {
		Success, Source, LatestBucket, Error, Details any
		RowsReceived, RowsChanged                     *int64
	}
	if !decodeMembers(data, map[string]any{
		"success":      &body.Success,
		"source":       &body.Source,
		"rowsReceived": &body.RowsReceived,
		"rowsChanged":  &body.RowsChanged,
		"latestBucket": &body.LatestBucket,
		"error":        &body.Error,
		"details":      &body.Details,
	}) {
		return uploadResult{}, c.fail(0, nil, "receiver upload returned an unreadable body")
	}
	if body.Success != true {
		if detail := describeReceiverError(body.Error, body.Details); detail != "" {
			return uploadResult{}, c.fail(0, nil, "receiver upload was not acknowledged (%s)", detail)
		}
		return uploadResult{}, c.fail(0, nil, "receiver upload was not acknowledged")
	}
	if source, ok := body.Source.(string); !ok || source != request.Source {
		return uploadResult{}, c.fail(0, nil, "receiver upload was acknowledged for another source")
	}
	if body.RowsReceived == nil || *body.RowsReceived != int64(request.RowCount) {
		return uploadResult{}, c.fail(0, nil, "receiver upload acknowledged %s rows of the %d sent", countOrNone(body.RowsReceived), request.RowCount)
	}
	if body.RowsChanged == nil || *body.RowsChanged < 0 {
		return uploadResult{}, c.fail(0, nil, "receiver upload answered without a valid rowsChanged")
	}
	// rowsChanged counts the uploaded rows the receiver inserted or updated.
	if *body.RowsChanged > *body.RowsReceived {
		return uploadResult{}, c.fail(0, nil, "receiver upload reported %d rows changed of the %d received", *body.RowsChanged, *body.RowsReceived)
	}
	if request.Checkpoint != "" && !cursorReaches(body.LatestBucket, request.Checkpoint) {
		return uploadResult{}, c.fail(0, nil, "receiver upload did not move its cursor to the checkpoint %s", request.Checkpoint)
	}
	return uploadResult{RowsReceived: *body.RowsReceived, RowsChanged: *body.RowsChanged}, nil
}

// decodeMembers decodes a receiver answer, which must be one JSON object, by
// the exact names of its members: each member named in targets that the
// answer carries is decoded into its target, and any other is ignored. It
// reports false for an answer that is not an object or a member that does not
// decode into its target. A tagged struct would not do: encoding/json matches
// its fields case-insensitively, so a "Success" member would overwrite the
// contract's "success". A repeated name keeps its last value, as in JSON.parse.
func decodeMembers(data []byte, targets map[string]any) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) != nil || members == nil {
		return false
	}
	for name, target := range targets {
		if raw, ok := members[name]; ok && json.Unmarshal(raw, target) != nil {
			return false
		}
	}
	return true
}

// cursorReaches reports whether an acknowledged latestBucket is an hour at or
// after checkpoint. Null, a missing value or anything that is not an hour
// does not reach it.
func cursorReaches(latestBucket any, checkpoint string) bool {
	value, ok := latestBucket.(string)
	if !ok {
		return false
	}
	latest, ok := parseHourBucket(value)
	if !ok {
		return false
	}
	want, ok := parseHourBucket(checkpoint)
	return ok && !latest.Before(want)
}

// countOrNone renders an optional count for an error text.
func countOrNone(n *int64) string {
	if n == nil {
		return "no"
	}
	return strconv.FormatInt(*n, 10)
}

// attemptResult is one answered attempt.
type attemptResult struct {
	status     int
	retryAfter string
	body       []byte
	// bodyErr is set when the body could not be read within the limit.
	bodyErr error
}

// call performs one receiver request with the retry policy: a 429 waits
// Retry-After, a 503 with `retryable: true` waits 2 s x (attempt + 1), at most
// five retries. Any other non-2xx answer, a redirect, a network error, a
// timeout or an unreadable 2xx body fails at once. It returns the 2xx body.
// payload, nil for a request without a body, builds the body before every
// attempt; its error ends the call and is returned as is.
func (c *receiverClient) call(ctx context.Context, method, target string, payload func() ([]byte, error), what string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		var body []byte
		if payload != nil {
			var err error
			if body, err = payload(); err != nil {
				return nil, err
			}
		}
		res, err := c.attempt(ctx, method, target, body)
		if err != nil {
			return nil, c.transportError(ctx, err, what)
		}
		if res.status >= 200 && res.status < 300 {
			if res.bodyErr != nil {
				return nil, c.fail(res.status, nil, "receiver %s returned an unreadable body: %v", what, res.bodyErr)
			}
			return res.body, nil
		}

		var errBody struct{ Error, Details, Retryable any }
		if res.bodyErr == nil {
			// Best effort: a body that is not an object leaves all three unset.
			_ = decodeMembers(res.body, map[string]any{
				"error":     &errBody.Error,
				"details":   &errBody.Details,
				"retryable": &errBody.Retryable,
			})
		}
		var delay time.Duration
		switch {
		case res.status == http.StatusTooManyRequests:
			delay = retryAfter(res.retryAfter, c.now())
		case res.status == http.StatusServiceUnavailable && errBody.Retryable == true:
			delay = retryable503Delay * time.Duration(attempt+1)
		}
		detail := describeReceiverError(errBody.Error, errBody.Details)
		if delay == 0 || attempt >= maxRetries {
			if detail != "" {
				return nil, c.fail(res.status, nil, "receiver %s answered %d (%s)", what, res.status, detail)
			}
			return nil, c.fail(res.status, nil, "receiver %s answered %d", what, res.status)
		}
		log.Printf("[usage-export] receiver %s answered %d; retrying in %s (retry %d of %d)", what, res.status, delay, attempt+1, maxRetries)
		if err := c.sleep(ctx, delay); err != nil {
			return nil, c.fail(0, err, "receiver %s cancelled while waiting to retry: %v", what, err)
		}
	}
}

// attempt sends one request under its own timeout and reads a bounded body.
func (c *receiverClient) attempt(ctx context.Context, method, target string, payload []byte) (attemptResult, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(attemptCtx, method, target, reader)
	if err != nil {
		return attemptResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.serviceKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return attemptResult{}, err
	}
	// The body was read or the read error recorded; a failed close adds
	// nothing.
	defer func() { _ = resp.Body.Close() }()
	res := attemptResult{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	switch {
	case err != nil:
		res.bodyErr = err
	case len(data) > maxResponseBytes:
		res.bodyErr = fmt.Errorf("the response exceeds %d bytes", maxResponseBytes)
	default:
		res.body = data
	}
	return res, nil
}

// transportError classifies a failed attempt: the caller's cancellation, the
// per-attempt timeout, a refused redirect or a network error.
func (c *receiverClient) transportError(ctx context.Context, err error, what string) error {
	switch {
	case ctx.Err() != nil:
		return c.fail(0, ctx.Err(), "receiver %s cancelled: %v", what, ctx.Err())
	case errors.Is(err, errRedirectRefused):
		return c.fail(0, errRedirectRefused, "receiver %s answered with a redirect; redirects are refused", what)
	case errors.Is(err, context.DeadlineExceeded):
		return c.fail(0, context.DeadlineExceeded, "receiver %s timed out after %s", what, c.timeout)
	default:
		return c.fail(0, nil, "receiver %s failed: %v", what, err)
	}
}

// fail builds a sanitized ReceiverError. cause must not carry a secret.
func (c *receiverClient) fail(status int, cause error, format string, args ...any) error {
	return &ReceiverError{Status: status, cause: cause, msg: sanitizeError(fmt.Sprintf(format, args...), c.serviceKey)}
}

// describeReceiverError joins the receiver's `error` string and at most ten
// of its `details` strings, as the reference exporter does. Nothing else of a
// response body or its headers ever reaches an error text.
func describeReceiverError(errValue, details any) string {
	var parts []string
	if s, ok := errValue.(string); ok && s != "" {
		parts = append(parts, s)
	}
	if list, ok := details.([]any); ok {
		if len(list) > maxErrorDetails {
			list = list[:maxErrorDetails]
		}
		var kept []string
		for _, item := range list {
			if s, ok := item.(string); ok {
				kept = append(kept, s)
			}
		}
		if joined := strings.Join(kept, "; "); joined != "" {
			parts = append(parts, joined)
		}
	}
	return strings.Join(parts, ": ")
}

const (
	// aliasPath is the fixed path of the key alias contract under the
	// configured base URL.
	aliasPath = "/api/service/gateway-key-aliases"
	// maxAliasEntries is the receiver's limit of aliases in one snapshot.
	maxAliasEntries = 1000
	// maxAliasBodyBytes is the receiver's limit of an encoded alias body.
	maxAliasBodyBytes = 1 << 20
)

// aliasSyncCode names why an alias sync did not end in a plain success. It is
// one of a fixed set (plus http_<status>), so it never carries receiver text.
type aliasSyncCode string

const (
	aliasCodeNotSupported    aliasSyncCode = "not_supported"
	aliasCodeUnavailable     aliasSyncCode = "unavailable"
	aliasCodeInvalidResponse aliasSyncCode = "invalid_response"
	aliasCodeRedirect        aliasSyncCode = "redirect"
	aliasCodeTimeout         aliasSyncCode = "timeout"
	aliasCodeNetwork         aliasSyncCode = "network"
	aliasCodeTooManyAliases  aliasSyncCode = "too_many_aliases"
	aliasCodeBodyTooLarge    aliasSyncCode = "body_too_large"
)

// aliasRequest is one alias snapshot to send; the client adds its source.
type aliasRequest struct {
	// GeneratedAt is the time the alias list was read (formatGeneratedAt).
	GeneratedAt string
	// Aliases is the complete snapshot; nil is sent as an empty list.
	Aliases []aliasEntry
	// OtherKeyHashes is omitted from the body when empty.
	OtherKeyHashes []string
}

// aliasBody is the wire form of an alias snapshot.
type aliasBody struct {
	Source         string       `json:"source"`
	GeneratedAt    string       `json:"generatedAt"`
	Aliases        []aliasEntry `json:"aliases"`
	OtherKeyHashes []string     `json:"otherKeyHashes,omitempty"`
}

// aliasResult is the receiver's answer to an accepted alias snapshot.
type aliasResult struct {
	Stored   int64
	Removed  int64
	Rejected int64
	Stale    bool
}

// putAliases sends the complete alias snapshot of the client's source. A
// failure is reduced to a code: call's error text can carry the receiver's
// `error`/`details`, which may echo an alias or a hash, so it is never
// returned. The returned error is only the run's cancellation (ctx.Err()),
// with no code. A snapshot over the receiver's limits is refused without a
// request, since a partial one would delete the rest on the receiver; a
// cancelled run is reported as cancelled before that local check.
func (c *receiverClient) putAliases(ctx context.Context, request aliasRequest) (aliasResult, aliasSyncCode, error) {
	if err := ctx.Err(); err != nil {
		return aliasResult{}, "", err
	}
	if len(request.Aliases) > maxAliasEntries {
		return aliasResult{}, aliasCodeTooManyAliases, nil
	}
	body := aliasBody{
		Source:         c.source,
		GeneratedAt:    request.GeneratedAt,
		Aliases:        request.Aliases,
		OtherKeyHashes: request.OtherKeyHashes,
	}
	if body.Aliases == nil {
		body.Aliases = []aliasEntry{}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		// aliasBody holds only strings and integers; this cannot happen.
		return aliasResult{}, aliasCodeInvalidResponse, nil
	}
	if len(payload) > maxAliasBodyBytes {
		return aliasResult{}, aliasCodeBodyTooLarge, nil
	}

	data, err := c.call(ctx, http.MethodPut, c.baseURL+aliasPath, func() ([]byte, error) { return payload, nil }, "alias sync")
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return aliasResult{}, "", ctxErr
		}
		return aliasResult{}, aliasFailureCode(err), nil
	}
	var answer struct {
		Stored, Removed, Rejected *int64
		Stale                     *bool
	}
	if !decodeMembers(data, map[string]any{
		"stored":   &answer.Stored,
		"removed":  &answer.Removed,
		"rejected": &answer.Rejected,
		"stale":    &answer.Stale,
	}) || answer.Stored == nil || answer.Removed == nil || answer.Rejected == nil || answer.Stale == nil ||
		*answer.Stored < 0 || *answer.Removed < 0 || *answer.Rejected < 0 {
		return aliasResult{}, aliasCodeInvalidResponse, nil
	}
	return aliasResult{Stored: *answer.Stored, Removed: *answer.Removed, Rejected: *answer.Rejected, Stale: *answer.Stale}, "", nil
}

// aliasFailureCode maps a failed alias request (not a cancellation) to its
// code. A refused redirect and a per-attempt timeout come first, since they
// carry no status; a 2xx status means the answer body was unreadable.
func aliasFailureCode(err error) aliasSyncCode {
	var receiverErr *ReceiverError
	status := 0
	if errors.As(err, &receiverErr) {
		status = receiverErr.Status
	}
	switch {
	case errors.Is(err, errRedirectRefused):
		return aliasCodeRedirect
	case errors.Is(err, context.DeadlineExceeded):
		return aliasCodeTimeout
	case status >= 200 && status < 300:
		return aliasCodeInvalidResponse
	case status == http.StatusNotFound:
		return aliasCodeNotSupported
	case status == http.StatusServiceUnavailable:
		return aliasCodeUnavailable
	case status != 0:
		return aliasSyncCode("http_" + strconv.Itoa(status))
	default:
		return aliasCodeNetwork
	}
}
