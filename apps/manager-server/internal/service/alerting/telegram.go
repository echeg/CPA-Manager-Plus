package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultTelegramBaseURL is the Bot API origin used when none is configured.
	DefaultTelegramBaseURL = "https://api.telegram.org"
	// DefaultTelegramSendDeadline bounds one Send, retries and waits included.
	DefaultTelegramSendDeadline = 60 * time.Second
	// TelegramMaxAttempts is the most requests one Send makes.
	TelegramMaxAttempts = 5
	// TelegramMaxTextRunes is the Bot API limit for one message text.
	TelegramMaxTextRunes = 4096

	defaultTelegramAttemptTimeout = 20 * time.Second
	defaultTelegramBackoff        = time.Second
	maxTelegramResponseBytes      = 64 * 1024
	maxTelegramDescriptionRunes   = 200
	telegramSendMessagePath       = "sendMessage"
	redactedPlaceholder           = "[redacted]"
)

// Telegram error reasons. With the status code and the redacted Telegram
// description they are the only text a TelegramError carries.
const (
	TelegramErrorRequest  = "request failed"
	TelegramErrorTimeout  = "timeout"
	TelegramErrorStatus   = "unexpected status"
	TelegramErrorRejected = "rejected"
	TelegramErrorDeadline = "deadline exceeded"
	TelegramErrorCanceled = "canceled"
	// TelegramErrorInvalidResponse is a 2xx answer that is not a Bot API
	// response with ok true: a proxy page, an empty or truncated body.
	TelegramErrorInvalidResponse = "invalid response"
)

// Configuration errors returned before any request is made.
var (
	ErrTelegramTokenMissing = errors.New("telegram bot token is not set")
	ErrTelegramChatMissing  = errors.New("telegram chat id is not set")
	ErrTelegramEmptyText    = errors.New("telegram message text is empty")
)

// botTokenLikePattern matches anything shaped like a Bot API token
// (<bot id>:<secret>), so a description echoing another token is redacted too.
var botTokenLikePattern = regexp.MustCompile(`\d{3,}:[A-Za-z0-9_-]{20,}`)

// TelegramError describes a failed sendMessage. It never carries the request
// URL (which holds the bot token) or the raw response body: only the HTTP
// status, a fixed reason and Telegram's description after redaction.
type TelegramError struct {
	StatusCode  int
	Description string
	Reason      string
	Attempts    int
	// RetryAfter is the part of a 429's wait that Send could not wait out:
	// all of it when it would outlast the deadline, what was left of it when
	// the context ended the send.
	RetryAfter time.Duration
	// RetryAfterAge is how long before Send returned Telegram answered that
	// 429: the time the context ended the wait, zero when Send returned at
	// once. A hold is ordered by Telegram's answer, not by the return.
	RetryAfterAge time.Duration
	cause         error
}

func (e *TelegramError) Error() string {
	if e == nil {
		return "telegram sendMessage failed"
	}
	var b strings.Builder
	b.WriteString("telegram sendMessage: ")
	switch {
	case e.Reason == TelegramErrorDeadline || e.Reason == TelegramErrorCanceled:
		b.WriteString(e.Reason)
		if e.StatusCode > 0 {
			fmt.Fprintf(&b, " (last HTTP %d", e.StatusCode)
			if e.Description != "" {
				b.WriteString(": " + e.Description)
			}
			b.WriteString(")")
		}
	case e.StatusCode > 0:
		fmt.Fprintf(&b, "HTTP %d", e.StatusCode)
		switch {
		case e.Description != "":
			b.WriteString(": " + e.Description)
		case e.Reason == TelegramErrorInvalidResponse:
			b.WriteString(": " + e.Reason)
		}
	default:
		b.WriteString(e.Reason)
		if e.Description != "" {
			b.WriteString(": " + e.Description)
		}
	}
	if e.Attempts > 1 {
		fmt.Fprintf(&b, " after %d attempts", e.Attempts)
	}
	return b.String()
}

// Unwrap exposes context.DeadlineExceeded or context.Canceled for errors.Is.
func (e *TelegramError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// TelegramNotifier sends messages to one chat through the Bot API.
type TelegramNotifier struct {
	baseURL    string
	token      string
	chatID     string
	httpClient *http.Client
	// deadline bounds one Send in total.
	deadline time.Duration
	// backoff is the first wait after a 5xx or transport error; it doubles.
	backoff time.Duration
	// sleep waits d or returns ctx.Err() early. Tests inject a recorder.
	sleep func(ctx context.Context, d time.Duration) error
}

// NewTelegramNotifier builds a notifier. An empty baseURL means
// DefaultTelegramBaseURL. Its client has a per-attempt timeout and refuses
// redirects, since a redirect would carry the token-bearing URL elsewhere.
func NewTelegramNotifier(baseURL, token, chatID string) *TelegramNotifier {
	hc := http.Client{Timeout: defaultTelegramAttemptTimeout}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = DefaultTelegramBaseURL
	}
	return &TelegramNotifier{
		baseURL:    baseURL,
		token:      strings.TrimSpace(token),
		chatID:     strings.TrimSpace(chatID),
		httpClient: &hc,
		deadline:   DefaultTelegramSendDeadline,
		backoff:    defaultTelegramBackoff,
		sleep:      sleepContext,
	}
}

type telegramRequest struct {
	ChatID                string `json:"chat_id"`
	Text                  string `json:"text"`
	ParseMode             string `json:"parse_mode"`
	DisableWebPagePreview bool   `json:"disable_web_page_preview"`
}

type telegramResponse struct {
	OK          *bool  `json:"ok"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// Send posts msg with HTML parse mode. It retries 429 after
// parameters.retry_after and 5xx or transport errors with exponential
// backoff, at most TelegramMaxAttempts times and within the total deadline;
// any other 4xx fails at once.
func (n *TelegramNotifier) Send(ctx context.Context, msg Message) error {
	if n.token == "" {
		return ErrTelegramTokenMissing
	}
	if n.chatID == "" {
		return ErrTelegramChatMissing
	}
	text := capTelegramText(msg.Text)
	if strings.TrimSpace(text) == "" {
		return ErrTelegramEmptyText
	}
	body, err := json.Marshal(telegramRequest{
		ChatID:                n.chatID,
		Text:                  text,
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	if err != nil {
		return &TelegramError{Reason: TelegramErrorRequest}
	}

	ctx, cancel := context.WithTimeout(ctx, n.deadline)
	defer cancel()

	backoff := n.backoff
	var last *TelegramError
	for attempt := 1; ; attempt++ {
		wait, retry, attemptErr := n.attempt(ctx, body)
		if attemptErr == nil {
			return nil
		}
		attemptErr.Attempts = attempt
		if ctxErr := ctx.Err(); ctxErr != nil {
			return contextFailure(ctxErr, last, attemptErr, attempt, attemptErr.RetryAfter)
		}
		last = attemptErr
		if !retry || attempt >= TelegramMaxAttempts {
			return last
		}
		if wait <= 0 {
			wait = backoff
			backoff *= 2
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			// Waiting would outlast the deadline: fail now with what we know.
			return last
		}
		slept := time.Now()
		if err := n.sleep(ctx, wait); err != nil {
			age := time.Since(slept)
			failure := contextFailure(err, last, nil, attempt, max(last.RetryAfter-age, 0))
			if failure.RetryAfter > 0 {
				failure.RetryAfterAge = age
			}
			return failure
		}
	}
}

// attempt makes one request. It returns the wait Telegram asked for (zero
// when none), whether the failure is retryable, and the failure.
func (n *TelegramNotifier) attempt(ctx context.Context, body []byte) (time.Duration, bool, *TelegramError) {
	target := n.baseURL + "/bot" + url.PathEscape(n.token) + "/" + telegramSendMessagePath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		// The parse error would quote the token-bearing URL.
		return 0, false, &TelegramError{Reason: TelegramErrorRequest}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := n.httpClient.Do(req)
	if err != nil {
		// *url.Error quotes the URL, so only the reason is kept.
		reason := TelegramErrorRequest
		var timeout interface{ Timeout() bool }
		if errors.As(err, &timeout) && timeout.Timeout() {
			reason = TelegramErrorTimeout
		}
		return 0, true, &TelegramError{Reason: reason}
	}
	defer func() { _ = res.Body.Close() }()
	data, readErr := io.ReadAll(io.LimitReader(res.Body, maxTelegramResponseBytes))
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxTelegramResponseBytes))

	var parsed telegramResponse
	decoded := readErr == nil && json.Unmarshal(data, &parsed) == nil
	description := ""
	if decoded {
		description = redactDescription(parsed.Description, n.token)
	}

	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		switch {
		case !decoded || parsed.OK == nil:
			// Only a Bot API answer proves delivery. Not retried at once: the
			// message may have gone out; the next round retries it.
			return 0, false, &TelegramError{StatusCode: res.StatusCode, Reason: TelegramErrorInvalidResponse}
		case !*parsed.OK:
			return 0, false, &TelegramError{StatusCode: res.StatusCode, Reason: TelegramErrorRejected, Description: description}
		}
		return 0, false, nil
	case res.StatusCode == http.StatusTooManyRequests:
		wait := time.Duration(0)
		if decoded && parsed.Parameters.RetryAfter > 0 {
			wait = time.Duration(parsed.Parameters.RetryAfter) * time.Second
		}
		return wait, true, &TelegramError{StatusCode: res.StatusCode, Reason: TelegramErrorStatus, Description: description, RetryAfter: wait}
	case res.StatusCode >= 500:
		return 0, true, &TelegramError{StatusCode: res.StatusCode, Reason: TelegramErrorStatus, Description: description}
	default:
		return 0, false, &TelegramError{StatusCode: res.StatusCode, Reason: TelegramErrorStatus, Description: description}
	}
}

// contextFailure reports a Send cut short by its context, keeping the status
// and description of the last answered attempt and retryAfter, the part of a
// 429's wait still to run.
func contextFailure(ctxErr error, last, current *TelegramError, attempts int, retryAfter time.Duration) *TelegramError {
	failure := &TelegramError{Reason: TelegramErrorDeadline, cause: context.DeadlineExceeded, Attempts: attempts, RetryAfter: retryAfter}
	if errors.Is(ctxErr, context.Canceled) {
		failure.Reason = TelegramErrorCanceled
		failure.cause = context.Canceled
	}
	if current != nil && current.StatusCode > 0 {
		last = current
	}
	if last != nil {
		failure.StatusCode = last.StatusCode
		failure.Description = last.Description
	}
	return failure
}

// redactDescription removes the bot token and anything token-shaped from a
// Telegram description, drops control characters and bounds its length.
func redactDescription(description, token string) string {
	if token != "" {
		description = strings.ReplaceAll(description, token, redactedPlaceholder)
		if escaped := url.PathEscape(token); escaped != token {
			description = strings.ReplaceAll(description, escaped, redactedPlaceholder)
		}
	}
	description = botTokenLikePattern.ReplaceAllString(description, redactedPlaceholder)
	description = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, description)
	return truncateRunes(strings.TrimSpace(description), maxTelegramDescriptionRunes)
}

// capTelegramText bounds text to TelegramMaxTextRunes. A cut never leaves a
// half tag, a half entity or an unclosed <b> (the only tag the templates
// use) behind, which Telegram would reject as unparseable.
func capTelegramText(text string) string {
	if utf8.RuneCountInString(text) <= TelegramMaxTextRunes {
		return text
	}
	const (
		ellipsis = "…"
		// reserve leaves room for the ellipsis and a closing </b>.
		reserve = 1 + len("</b>")
	)
	runes := []rune(text)
	cut := string(runes[:TelegramMaxTextRunes-reserve])
	if open := strings.LastIndexByte(cut, '<'); open >= 0 && !strings.Contains(cut[open:], ">") {
		cut = cut[:open]
	}
	if amp := strings.LastIndexByte(cut, '&'); amp >= 0 && !strings.Contains(cut[amp:], ";") {
		cut = cut[:amp]
	}
	cut += ellipsis
	if strings.LastIndex(cut, "<b>") > strings.LastIndex(cut, "</b>") {
		cut += "</b>"
	}
	return cut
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
