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
	// ErrInvalidSource rejects a source name outside the receiver's pattern.
	ErrInvalidSource = errors.New("the source must be 1 to 32 lowercase letters, digits or dashes, starting with a letter or digit")
	// ErrServiceKeyRequired rejects a client without a service key.
	ErrServiceKeyRequired = errors.New("the service key is required")

	// errRedirectRefused is returned by CheckRedirect: the service key must
	// only ever reach the origin it was saved for.
	errRedirectRefused = errors.New("redirects are refused")
)

var sourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// validateSource checks a source name against the receiver's pattern.
func validateSource(source string) error {
	if !sourcePattern.MatchString(source) {
		return ErrInvalidSource
	}
	return nil
}

// normalizeReceiverBaseURL validates a receiver base URL and returns its
// canonical form: lowercase scheme and host, no default port, trailing
// slashes trimmed. HTTPS is required except on localhost, 127.0.0.1 and
// [::1]; userinfo, a query and a fragment are refused.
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
	host := strings.ToLower(u.Hostname())
	if scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return "", ErrReceiverURLInsecure
	}
	port := u.Port()
	if port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", ErrReceiverURLInvalid
		}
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

// fetchState reads the receiver's cursor for the client's source.
func (c *receiverClient) fetchState(ctx context.Context) (receiverState, error) {
	target := c.baseURL + receiverPath + "?source=" + url.QueryEscape(c.source)
	data, err := c.call(ctx, http.MethodGet, target, nil, "state request")
	if err != nil {
		return receiverState{}, err
	}
	var body *struct {
		LatestBucket any `json:"latestBucket"`
	}
	if err := json.Unmarshal(data, &body); err != nil || body == nil {
		return receiverState{}, c.fail(0, nil, "receiver state request returned an unreadable body")
	}
	var state receiverState
	if latest, ok := body.LatestBucket.(string); ok {
		state.LatestBucket = &latest
	}
	return state, nil
}

// upload sends one request body and returns the receiver's counts.
func (c *receiverClient) upload(ctx context.Context, request uploadRequest) (uploadResult, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return uploadResult{}, c.fail(0, nil, "encoding the upload failed: %v", err)
	}
	data, err := c.call(ctx, http.MethodPost, c.baseURL+receiverPath, payload, "upload")
	if err != nil {
		return uploadResult{}, err
	}
	var body *struct {
		RowsReceived int64 `json:"rowsReceived"`
		RowsChanged  int64 `json:"rowsChanged"`
	}
	if err := json.Unmarshal(data, &body); err != nil || body == nil {
		return uploadResult{}, c.fail(0, nil, "receiver upload returned an unreadable body")
	}
	return uploadResult{RowsReceived: body.RowsReceived, RowsChanged: body.RowsChanged}, nil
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
func (c *receiverClient) call(ctx context.Context, method, target string, payload []byte, what string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		res, err := c.attempt(ctx, method, target, payload)
		if err != nil {
			return nil, c.transportError(ctx, err, what)
		}
		if res.status >= 200 && res.status < 300 {
			if res.bodyErr != nil {
				return nil, c.fail(res.status, nil, "receiver %s returned an unreadable body: %v", what, res.bodyErr)
			}
			return res.body, nil
		}

		var errBody struct {
			Error     any `json:"error"`
			Details   any `json:"details"`
			Retryable any `json:"retryable"`
		}
		if res.bodyErr == nil {
			_ = json.Unmarshal(res.body, &errBody)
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
	defer resp.Body.Close()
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
