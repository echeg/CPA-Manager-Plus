package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// Synthetic values: shaped like a Bot API token, never a real one.
const (
	tgTestToken    = "123456789:AAFakeTokenForTestsOnly_abcdefghijk"
	otherBotToken  = "987654321:BBAnotherFakeToken-zyxwvutsrqpo"
	testChatID     = "-1001234567890"
	testAlertsText = "🔴 <b>Claude</b>: доступно 0 из 7 подписок."
)

type telegramReply struct {
	status int
	body   string
	// hang blocks until the request context ends.
	hang bool
}

type telegramStub struct {
	t       *testing.T
	server  *httptest.Server
	mu      sync.Mutex
	replies []telegramReply
	calls   []recordedTelegramCall
}

type recordedTelegramCall struct {
	method      string
	path        string
	contentType string
	body        string
}

func newTelegramStub(t *testing.T, replies ...telegramReply) *telegramStub {
	t.Helper()
	stub := &telegramStub{t: t, replies: replies}
	stub.server = httptest.NewServer(http.HandlerFunc(stub.serve))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *telegramStub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.calls = append(s.calls, recordedTelegramCall{
		method:      r.Method,
		path:        r.URL.Path,
		contentType: r.Header.Get("Content-Type"),
		body:        string(body),
	})
	reply := telegramReply{status: http.StatusOK, body: `{"ok":true,"result":{"message_id":1}}`}
	if len(s.replies) > 0 {
		reply = s.replies[0]
		if len(s.replies) > 1 {
			s.replies = s.replies[1:]
		}
	}
	s.mu.Unlock()
	if reply.hang {
		<-r.Context().Done()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(reply.status)
	_, _ = io.WriteString(w, reply.body)
}

func (s *telegramStub) recorded() []recordedTelegramCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedTelegramCall(nil), s.calls...)
}

type sleepRecorder struct {
	mu     sync.Mutex
	sleeps []time.Duration
}

func (r *sleepRecorder) sleep(ctx context.Context, d time.Duration) error {
	r.mu.Lock()
	r.sleeps = append(r.sleeps, d)
	r.mu.Unlock()
	return ctx.Err()
}

func (r *sleepRecorder) recorded() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.sleeps...)
}

func newTestNotifier(baseURL string) (*TelegramNotifier, *sleepRecorder) {
	notifier := NewTelegramNotifier(baseURL, tgTestToken, testChatID)
	recorder := &sleepRecorder{}
	notifier.sleep = recorder.sleep
	return notifier, recorder
}

// assertErrorHasNoSecrets checks every rendering of err, plus captured logs.
func assertErrorHasNoSecrets(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	haystacks := []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		haystacks = append(haystacks, unwrapped.Error())
	}
	assertNoSecrets(t, haystacks, tgTestToken, otherBotToken, "AAFakeTokenForTestsOnly_abc")
}

func asTelegramError(t *testing.T, err error) *TelegramError {
	t.Helper()
	var tgErr *TelegramError
	if !errors.As(err, &tgErr) {
		t.Fatalf("error %v (%T) is not a *TelegramError", err, err)
	}
	return tgErr
}

func durations(seconds ...int) []time.Duration {
	out := make([]time.Duration, 0, len(seconds))
	for _, s := range seconds {
		out = append(out, time.Duration(s)*time.Second)
	}
	return out
}

func equalDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTelegramSendSuccessExactRequest(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t)
	notifier, sleeps := newTestNotifier(stub.server.URL + "/")

	if err := notifier.Send(context.Background(), Message{Text: testAlertsText}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := stub.recorded()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.method != http.MethodPost {
		t.Errorf("method = %q, want POST", call.method)
	}
	if want := "/bot" + tgTestToken + "/sendMessage"; call.path != want {
		t.Errorf("path = %q, want %q", call.path, want)
	}
	if call.contentType != "application/json" {
		t.Errorf("content type = %q", call.contentType)
	}
	want := `{"chat_id":"-1001234567890","text":"` + testAlertsText + `","parse_mode":"HTML","disable_web_page_preview":true}`
	wantJSON, _ := json.Marshal(json.RawMessage(want))
	if call.body != string(wantJSON) {
		t.Errorf("body = %s\nwant  %s", call.body, wantJSON)
	}
	if got := sleeps.recorded(); len(got) != 0 {
		t.Errorf("sleeps = %v, want none", got)
	}
	assertNoSecrets(t, nil, tgTestToken)
}

func TestTelegramSendHonoursRetryAfterOn429(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusTooManyRequests, body: `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`},
		telegramReply{status: http.StatusOK, body: `{"ok":true}`},
	)
	notifier, sleeps := newTestNotifier(stub.server.URL)

	if err := notifier.Send(context.Background(), Message{Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := len(stub.recorded()); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
	if got, want := sleeps.recorded(), durations(7); !equalDurations(got, want) {
		t.Errorf("sleeps = %v, want %v", got, want)
	}
}

func TestTelegramSend429WithoutRetryAfterBacksOff(t *testing.T) {
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusTooManyRequests, body: `{"ok":false,"description":"Too Many Requests"}`},
		telegramReply{status: http.StatusOK, body: `{"ok":true}`},
	)
	notifier, sleeps := newTestNotifier(stub.server.URL)

	if err := notifier.Send(context.Background(), Message{Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got, want := sleeps.recorded(), durations(1); !equalDurations(got, want) {
		t.Errorf("sleeps = %v, want %v", got, want)
	}
}

func TestTelegramSend429RetryAfterBeyondDeadlineFailsAtOnce(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusTooManyRequests, body: `{"ok":false,"description":"Too Many Requests: retry after 120","parameters":{"retry_after":120}}`},
	)
	notifier, sleeps := newTestNotifier(stub.server.URL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	tgErr := asTelegramError(t, err)
	if tgErr.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429", tgErr.StatusCode)
	}
	if got := len(stub.recorded()); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
	if got := sleeps.recorded(); len(got) != 0 {
		t.Errorf("sleeps = %v, want none", got)
	}
}

func TestTelegramSend429RetryAfterIsReported(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusTooManyRequests, body: `{"ok":false,"description":"Too Many Requests: retry after 120","parameters":{"retry_after":120}}`},
	)
	notifier, _ := newTestNotifier(stub.server.URL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	if tgErr := asTelegramError(t, err); tgErr.RetryAfter != 120*time.Second || tgErr.RetryAfterAge != 0 {
		t.Errorf("retry after = %v (age %v), want 2m0s just answered", tgErr.RetryAfter, tgErr.RetryAfterAge)
	}
}

func TestTelegramSendRetries5xxThenSucceeds(t *testing.T) {
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusBadGateway, body: `<html>bad gateway</html>`},
		telegramReply{status: http.StatusInternalServerError, body: `{"ok":false,"description":"Internal Server Error"}`},
		telegramReply{status: http.StatusOK, body: `{"ok":true}`},
	)
	notifier, sleeps := newTestNotifier(stub.server.URL)

	if err := notifier.Send(context.Background(), Message{Text: "hi"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := len(stub.recorded()); got != 3 {
		t.Fatalf("calls = %d, want 3", got)
	}
	if got, want := sleeps.recorded(), durations(1, 2); !equalDurations(got, want) {
		t.Errorf("sleeps = %v, want %v", got, want)
	}
}

func TestTelegramSend5xxStopsAfterMaxAttempts(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusServiceUnavailable, body: `{"ok":false,"description":"Service Unavailable"}`},
	)
	notifier, sleeps := newTestNotifier(stub.server.URL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	tgErr := asTelegramError(t, err)
	if tgErr.StatusCode != http.StatusServiceUnavailable || tgErr.Attempts != TelegramMaxAttempts {
		t.Errorf("error = %+v, want 503 after %d attempts", tgErr, TelegramMaxAttempts)
	}
	if got := len(stub.recorded()); got != TelegramMaxAttempts {
		t.Errorf("calls = %d, want %d", got, TelegramMaxAttempts)
	}
	if got, want := sleeps.recorded(), durations(1, 2, 4, 8); !equalDurations(got, want) {
		t.Errorf("sleeps = %v, want %v", got, want)
	}
}

func TestTelegramSend400DoesNotRetry(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusBadRequest, body: `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`},
	)
	notifier, sleeps := newTestNotifier(stub.server.URL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	tgErr := asTelegramError(t, err)
	if tgErr.StatusCode != http.StatusBadRequest || tgErr.Description != "Bad Request: chat not found" {
		t.Errorf("error = %+v", tgErr)
	}
	if want := "telegram sendMessage: HTTP 400: Bad Request: chat not found"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	if got := len(stub.recorded()); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
	if got := sleeps.recorded(); len(got) != 0 {
		t.Errorf("sleeps = %v, want none", got)
	}
}

func TestTelegramSendRejectedOK200(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t, telegramReply{status: http.StatusOK, body: `{"ok":false,"description":"odd"}`})
	notifier, _ := newTestNotifier(stub.server.URL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	if tgErr := asTelegramError(t, err); tgErr.Reason != TelegramErrorRejected {
		t.Errorf("reason = %q, want %q", tgErr.Reason, TelegramErrorRejected)
	}
}

func TestTelegramSendInvalid2xxIsNotDelivery(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", ""},
		{"truncated", `{"ok":tr`},
		{"proxy page", `<html>captive portal</html>`},
		{"no ok field", `{"result":{"message_id":1}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			stub := newTelegramStub(t, telegramReply{status: http.StatusOK, body: tc.body})
			notifier, sleeps := newTestNotifier(stub.server.URL)

			err := notifier.Send(context.Background(), Message{Text: "hi"})
			assertErrorHasNoSecrets(t, err)
			tgErr := asTelegramError(t, err)
			if tgErr.Reason != TelegramErrorInvalidResponse || tgErr.StatusCode != http.StatusOK {
				t.Errorf("error = %+v, want an invalid 200 response", tgErr)
			}
			if !strings.Contains(err.Error(), "HTTP 200: invalid response") {
				t.Errorf("error text = %q", err.Error())
			}
			if got := len(stub.recorded()); got != 1 {
				t.Errorf("calls = %d, want 1: not retried within the send", got)
			}
			if got := sleeps.recorded(); len(got) != 0 {
				t.Errorf("sleeps = %v, want none", got)
			}
		})
	}
}

func TestTelegramSendDeadlineExceeded(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t, telegramReply{hang: true})
	notifier, _ := newTestNotifier(stub.server.URL)
	notifier.deadline = 50 * time.Millisecond

	started := time.Now()
	err := notifier.Send(context.Background(), Message{Text: "hi"})
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("Send took %v, want about the deadline", elapsed)
	}
	assertErrorHasNoSecrets(t, err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("errors.Is(err, DeadlineExceeded) = false for %v", err)
	}
	if tgErr := asTelegramError(t, err); tgErr.Reason != TelegramErrorDeadline {
		t.Errorf("reason = %q, want %q", tgErr.Reason, TelegramErrorDeadline)
	}
}

func TestTelegramSendDeadlineKeepsLastStatus(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusBadGateway, body: `{"ok":false,"description":"Bad Gateway"}`},
	)
	notifier, _ := newTestNotifier(stub.server.URL)
	notifier.sleep = func(ctx context.Context, _ time.Duration) error { return context.DeadlineExceeded }

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	tgErr := asTelegramError(t, err)
	if tgErr.Reason != TelegramErrorDeadline || tgErr.StatusCode != http.StatusBadGateway {
		t.Errorf("error = %+v, want deadline with last status 502", tgErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("errors.Is(err, DeadlineExceeded) = false")
	}
}

func TestTelegramSendCanceledContext(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t)
	notifier, _ := newTestNotifier(stub.server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := notifier.Send(ctx, Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("errors.Is(err, Canceled) = false for %v", err)
	}
}

func TestTelegramSendTransportErrorRetriesWithoutLeakingURL(t *testing.T) {
	captureLogs(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	baseURL := closed.URL
	closed.Close()
	notifier, sleeps := newTestNotifier(baseURL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	tgErr := asTelegramError(t, err)
	if tgErr.Reason != TelegramErrorRequest || tgErr.Attempts != TelegramMaxAttempts {
		t.Errorf("error = %+v, want request failure after %d attempts", tgErr, TelegramMaxAttempts)
	}
	if strings.Contains(err.Error(), baseURL) {
		t.Errorf("error %q quotes the base URL", err.Error())
	}
	if got, want := sleeps.recorded(), durations(1, 2, 4, 8); !equalDurations(got, want) {
		t.Errorf("sleeps = %v, want %v", got, want)
	}
}

func TestTelegramSendRedactsTokenEchoedInDescription(t *testing.T) {
	cases := []struct {
		name   string
		status int
	}{
		{"400", http.StatusBadRequest},
		{"401", http.StatusUnauthorized},
		{"429", http.StatusTooManyRequests},
		{"500", http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			description := fmt.Sprintf("Unauthorized: bot%s and %s https://api.telegram.org/bot%s/sendMessage\x00\n",
				tgTestToken, otherBotToken, tgTestToken)
			body, _ := json.Marshal(map[string]any{"ok": false, "description": description, "parameters": map[string]any{"retry_after": 120}})
			stub := newTelegramStub(t, telegramReply{status: tc.status, body: string(body)})
			notifier, _ := newTestNotifier(stub.server.URL)
			notifier.sleep = func(context.Context, time.Duration) error { return nil }

			err := notifier.Send(context.Background(), Message{Text: "hi"})
			assertErrorHasNoSecrets(t, err)
			tgErr := asTelegramError(t, err)
			if !strings.Contains(tgErr.Description, redactedPlaceholder) {
				t.Errorf("description %q is not redacted", tgErr.Description)
			}
			if strings.ContainsAny(tgErr.Description, "\x00\n") {
				t.Errorf("description %q keeps control characters", tgErr.Description)
			}
		})
	}
}

func TestTelegramSendDoesNotFollowRedirects(t *testing.T) {
	captureLogs(t)
	var followed bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed = true
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	notifier, _ := newTestNotifier(redirect.URL)

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	if followed {
		t.Error("redirect was followed with the token-bearing URL")
	}
	if tgErr := asTelegramError(t, err); tgErr.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("status = %d, want 307", tgErr.StatusCode)
	}
}

func TestTelegramSendConfigurationErrors(t *testing.T) {
	stub := newTelegramStub(t)
	cases := []struct {
		name  string
		token string
		chat  string
		text  string
		want  error
	}{
		{"no token", "", testChatID, "hi", ErrTelegramTokenMissing},
		{"no chat", tgTestToken, " ", "hi", ErrTelegramChatMissing},
		{"empty text", tgTestToken, testChatID, "  ", ErrTelegramEmptyText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			notifier := NewTelegramNotifier(stub.server.URL, tc.token, tc.chat)
			if err := notifier.Send(context.Background(), Message{Text: tc.text}); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if got := len(stub.recorded()); got != 0 {
		t.Errorf("calls = %d, want none", got)
	}
}

func TestNewTelegramNotifierDefaultBaseURL(t *testing.T) {
	for _, baseURL := range []string{"", "  "} {
		if got := NewTelegramNotifier(baseURL, tgTestToken, testChatID).baseURL; got != DefaultTelegramBaseURL {
			t.Errorf("baseURL(%q) = %q, want %q", baseURL, got, DefaultTelegramBaseURL)
		}
	}
	if got := NewTelegramNotifier("https://tg.example/", tgTestToken, testChatID).baseURL; got != "https://tg.example" {
		t.Errorf("trailing slash kept: %q", got)
	}
}

func TestTelegramSendCapsText(t *testing.T) {
	stub := newTelegramStub(t)
	notifier, _ := newTestNotifier(stub.server.URL)
	text := "<b>" + strings.Repeat("я", TelegramMaxTextRunes+500) + "</b>"

	if err := notifier.Send(context.Background(), Message{Text: text}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	var sent telegramRequest
	if err := json.Unmarshal([]byte(stub.recorded()[0].body), &sent); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if n := utf8.RuneCountInString(sent.Text); n > TelegramMaxTextRunes {
		t.Errorf("text has %d runes, want <= %d", n, TelegramMaxTextRunes)
	}
	if !strings.HasSuffix(sent.Text, "…</b>") {
		t.Errorf("capped text does not close its tag: ...%q", sent.Text[len(sent.Text)-20:])
	}
}

func TestCapTelegramText(t *testing.T) {
	short := "<b>ok</b> &amp;"
	if got := capTelegramText(short); got != short {
		t.Errorf("short text changed: %q", got)
	}
	limit := TelegramMaxTextRunes - 5 // where the cut lands
	cases := []struct {
		name string
		text string
		bad  string
	}{
		{"half entity", strings.Repeat("a", limit-3) + "&amp;" + strings.Repeat("b", 100), "&am"},
		{"half tag", strings.Repeat("a", limit-2) + "</b>" + strings.Repeat("b", 100), "</"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := capTelegramText(tc.text)
			if n := utf8.RuneCountInString(got); n > TelegramMaxTextRunes {
				t.Errorf("runes = %d", n)
			}
			if strings.HasSuffix(strings.TrimSuffix(got, "…"), tc.bad) {
				t.Errorf("cut leaves %q behind: ...%q", tc.bad, got[len(got)-10:])
			}
		})
	}
}

func TestTelegramNotifierImplementsNotifier(t *testing.T) {
	var _ Notifier = NewTelegramNotifier("", tgTestToken, testChatID)
}

func TestTelegramSendCanceledWaitKeepsTheRetryAfterLeft(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusTooManyRequests, body: `{"ok":false,"description":"Too Many Requests: retry after 40","parameters":{"retry_after":40}}`},
	)
	notifier, _ := newTestNotifier(stub.server.URL)
	// The operator closes the test request while Send waits out the 429.
	const waited = 20 * time.Millisecond
	notifier.sleep = func(context.Context, time.Duration) error {
		time.Sleep(waited)
		return context.Canceled
	}

	err := notifier.Send(context.Background(), Message{Text: "hi"})
	assertErrorHasNoSecrets(t, err)
	tgErr := asTelegramError(t, err)
	if tgErr.Reason != TelegramErrorCanceled || tgErr.StatusCode != http.StatusTooManyRequests {
		t.Errorf("error = %+v, want canceled with last status 429", tgErr)
	}
	if tgErr.RetryAfter <= 30*time.Second || tgErr.RetryAfter > 40*time.Second-waited {
		t.Errorf("retry after = %v, want what is left of 40s", tgErr.RetryAfter)
	}
	// The age dates the 429 back to Telegram's answer, before the wait.
	if tgErr.RetryAfterAge < waited || tgErr.RetryAfterAge > 10*time.Second ||
		tgErr.RetryAfter+tgErr.RetryAfterAge != 40*time.Second {
		t.Errorf("retry after age = %v (left %v), want the time waited of 40s", tgErr.RetryAfterAge, tgErr.RetryAfter)
	}
}

func TestTelegramSendWaitedOutRetryAfterIsNotReported(t *testing.T) {
	captureLogs(t)
	stub := newTelegramStub(t,
		telegramReply{status: http.StatusTooManyRequests, body: `{"ok":false,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`},
	)
	notifier, _ := newTestNotifier(stub.server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The wait runs out, then the send is canceled before the retry answers.
	notifier.sleep = func(context.Context, time.Duration) error {
		cancel()
		return nil
	}

	err := notifier.Send(ctx, Message{Text: "hi"})
	tgErr := asTelegramError(t, err)
	if tgErr.Reason != TelegramErrorCanceled || tgErr.RetryAfter != 0 {
		t.Errorf("error = %+v, want canceled without a retry_after left", tgErr)
	}
}
