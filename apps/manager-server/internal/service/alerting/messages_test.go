package alerting

import (
	"strings"
	"testing"
	"time"
)

var msgNow = time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)

func ms(t time.Time) int64 { return t.UnixMilli() }

func TestRenderTransitionTemplates(t *testing.T) {
	downData := AlertData{
		Provider: ProviderClaude, AuthIndex: "a1", Label: "work@example.com", FailureCount: 3,
		FirstFailureAtMS: ms(msgNow.Add(-6 * time.Minute)), LastStatusCode: 502, LastFailSummary: "bad gateway",
	}
	capacityCritical := AlertData{Provider: ProviderClaude, Available: 0, Total: 7, NextResetAtMS: ms(msgNow.Add(6 * time.Hour))}
	forecastData := AlertData{
		Provider: ProviderCodex, ETAAtMS: ms(msgNow.Add(5 * time.Hour)), RemainingPercent: 12.345,
		BurnPerHour: 2.1, HorizonHours: 12,
	}
	fallbackData := AlertData{
		Provider: ProviderClaude, Target: "Mac mini", RequestCount: 43,
		StartedAtMS: ms(msgNow.Add(-3 * time.Hour)), LastAtMS: ms(msgNow.Add(-15 * time.Minute)),
	}
	cpaData := AlertData{LastPollAtMS: ms(msgNow.Add(-6 * time.Minute)), LastError: "GET /v8/management/credentials: timeout"}

	cases := []struct {
		name   string
		t      Transition
		ru, en []string
	}{
		{
			name: "down fired",
			t:    Transition{Kind: KindDown, Type: TransitionFired, Severity: SeverityCritical, Data: downData},
			ru:   []string{"🔴 <b>Claude</b>: подписка work@example.com не отвечает.", "3 ошибки подряд с 16:54 (6 мин назад)", "Последняя: HTTP 502 — bad gateway."},
			en:   []string{"🔴 <b>Claude</b>: subscription work@example.com stopped answering.", "3 failures in a row since 16:54 (6 min ago)", "Last: HTTP 502 — bad gateway."},
		},
		{
			name: "down resolved",
			t:    Transition{Kind: KindDown, Type: TransitionResolved, Severity: SeverityCritical, Data: downData},
			ru:   []string{"✅ <b>Claude</b>: подписка work@example.com снова отвечает."},
			en:   []string{"✅ <b>Claude</b>: subscription work@example.com is answering again."},
		},
		{
			name: "down resolved by removal",
			t: Transition{Kind: KindDown, Type: TransitionResolved, Severity: SeverityCritical,
				Data: AlertData{Provider: ProviderClaude, AuthIndex: "a1", Label: "work@example.com", Removed: true}},
			ru: []string{"✅ <b>Claude</b>: подписка work@example.com отключена или удалена в CPA."},
			en: []string{"✅ <b>Claude</b>: subscription work@example.com was disabled or removed in CPA."},
		},
		{
			name: "capacity critical",
			t:    Transition{Kind: KindCapacity, Type: TransitionFired, Severity: SeverityCritical, Data: capacityCritical},
			ru:   []string{"🔴 <b>Claude</b>: доступно 0 из 7 подписок. Ближайший сброс 23:00 (через 6 ч)."},
			en:   []string{"🔴 <b>Claude</b>: 0 of 7 subscriptions available. Next reset 23:00 (in 6 h)."},
		},
		{
			name: "capacity warning",
			t: Transition{Kind: KindCapacity, Type: TransitionFired, Severity: SeverityWarning,
				Data: AlertData{Provider: ProviderCodex, Available: 1, Total: 6}},
			ru: []string{"🟡 <b>Codex</b>: доступна 1 из 6 подписок."},
			en: []string{"🟡 <b>Codex</b>: 1 of 6 subscriptions available."},
		},
		{
			name: "capacity escalation",
			t: Transition{Kind: KindCapacity, Type: TransitionEscalated, Severity: SeverityCritical,
				PreviousSeverity: SeverityWarning, Data: capacityCritical},
			ru: []string{"🔴 <b>Claude</b>: доступно 0 из 7 подписок."},
			en: []string{"🔴 <b>Claude</b>: 0 of 7 subscriptions available."},
		},
		{
			name: "capacity de-escalation",
			t: Transition{Kind: KindCapacity, Type: TransitionDeescalated, Severity: SeverityWarning,
				PreviousSeverity: SeverityCritical, Data: AlertData{Provider: ProviderClaude, Available: 1, Total: 7}},
			ru: []string{"🟡 <b>Claude</b>: снова доступна 1 из 7."},
			en: []string{"🟡 <b>Claude</b>: 1 of 7 available again."},
		},
		{
			name: "capacity resolved",
			t: Transition{Kind: KindCapacity, Type: TransitionResolved, Severity: SeverityWarning,
				Data: AlertData{Provider: ProviderClaude, Available: 2, Total: 7}},
			ru: []string{"✅ <b>Claude</b>: доступны 2 из 7 подписок."},
			en: []string{"✅ <b>Claude</b>: 2 of 7 subscriptions available."},
		},
		{
			name: "capacity resolved with an empty pool",
			t:    Transition{Kind: KindCapacity, Type: TransitionResolved, Data: AlertData{Provider: ProviderClaude}},
			ru:   []string{"✅ <b>Claude</b>: в пуле не осталось включённых подписок."},
			en:   []string{"✅ <b>Claude</b>: no enabled subscriptions left in the pool."},
		},
		{
			name: "forecast fired",
			t:    Transition{Kind: KindForecast, Type: TransitionFired, Severity: SeverityWarning, Data: forecastData},
			ru:   []string{"🟡 <b>Codex</b>: пул подписок закончится через ~5 ч (к 22:00).", "Осталось 12.3%, расход 2.1%/ч."},
			en:   []string{"🟡 <b>Codex</b>: subscription pool runs out in ~5 h (by 22:00).", "Remaining 12.3%, burn 2.1%/h."},
		},
		{
			name: "forecast fired with a passed ETA",
			t: Transition{Kind: KindForecast, Type: TransitionFired, Severity: SeverityWarning,
				Data: AlertData{Provider: ProviderCodex, ETAAtMS: ms(msgNow.Add(-10 * time.Minute)), RemainingPercent: 0}},
			ru: []string{"🟡 <b>Codex</b>: по прогнозу пул подписок закончился к 16:50."},
			en: []string{"🟡 <b>Codex</b>: subscription pool was forecast to run out by 16:50."},
		},
		{
			name: "forecast resolved",
			t:    Transition{Kind: KindForecast, Type: TransitionResolved, Severity: SeverityWarning, Data: forecastData},
			ru:   []string{"✅ <b>Codex</b>: прогноз снят — пула хватит дольше 12 ч."},
			en:   []string{"✅ <b>Codex</b>: forecast cleared — the pool lasts beyond 12 h."},
		},
		{
			name: "fallback opened",
			t:    Transition{Kind: KindFallback, Type: TransitionFired, Severity: SeverityWarning, Data: fallbackData},
			ru:   []string{"🟡 <b>Claude</b>: запросы идут через фолбэк: Mac mini."},
			en:   []string{"🟡 <b>Claude</b>: requests are going to the fallback: Mac mini."},
		},
		{
			name: "fallback opened without target",
			t:    Transition{Kind: KindFallback, Type: TransitionFired, Severity: SeverityWarning, Data: AlertData{Provider: ProviderClaude}},
			ru:   []string{"фолбэк: API-ключ."},
			en:   []string{"fallback: API key."},
		},
		{
			name: "fallback closed",
			t:    Transition{Kind: KindFallback, Type: TransitionResolved, Severity: SeverityWarning, Data: fallbackData},
			ru:   []string{"✅ <b>Claude</b>: фолбэк завершён: 43 запроса за 3 ч."},
			en:   []string{"✅ <b>Claude</b>: fallback ended: 43 requests over 3 h."},
		},
		{
			name: "fallback closed within a minute",
			t: Transition{Kind: KindFallback, Type: TransitionResolved, Severity: SeverityWarning,
				Data: AlertData{Provider: ProviderClaude, RequestCount: 1, StartedAtMS: ms(msgNow), LastAtMS: ms(msgNow)}},
			ru: []string{"✅ <b>Claude</b>: фолбэк завершён: 1 запрос за &lt;1 мин."},
			en: []string{"✅ <b>Claude</b>: fallback ended: 1 request over &lt;1 min."},
		},
		{
			name: "cpa unreachable",
			t:    Transition{Kind: KindCPAUnreachable, Type: TransitionFired, Severity: SeverityCritical, Data: cpaData},
			ru:   []string{"🔴 CPA недоступен, последний успешный опрос 16:54 (6 мин назад).", "Ошибка: GET /v8/management/credentials: timeout."},
			en:   []string{"🔴 CPA is unreachable, last successful poll 16:54 (6 min ago).", "Error: GET /v8/management/credentials: timeout."},
		},
		{
			name: "cpa reachable again",
			t:    Transition{Kind: KindCPAUnreachable, Type: TransitionResolved, Severity: SeverityCritical, Data: cpaData},
			ru:   []string{"✅ CPA снова доступен."},
			en:   []string{"✅ CPA is reachable again."},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for lang, want := range map[string][]string{LanguageRU: tc.ru, LanguageEN: tc.en} {
				text := RenderTransition(lang, tc.t, msgNow, time.UTC).Text
				assertTelegramHTML(t, text)
				for _, fragment := range want {
					if !strings.Contains(text, fragment) {
						t.Errorf("%s text %q does not contain %q", lang, text, fragment)
					}
				}
			}
		})
	}
}

func TestRenderTest(t *testing.T) {
	ru := RenderTest(LanguageRU, msgNow, time.UTC).Text
	en := RenderTest(LanguageEN, msgNow, time.UTC).Text
	if !strings.Contains(ru, "тестовое сообщение (17:00)") || !strings.Contains(en, "test message (17:00)") {
		t.Fatalf("test messages: %q / %q", ru, en)
	}
}

func TestRenderUnknownLanguageFallsBackToRussian(t *testing.T) {
	tr := Transition{Kind: KindCPAUnreachable, Type: TransitionResolved}
	if got := RenderTransition("de", tr, msgNow, time.UTC).Text; got != "✅ CPA снова доступен." {
		t.Fatalf("got %q", got)
	}
	if got := RenderTransition(" EN ", tr, msgNow, time.UTC).Text; got != "✅ CPA is reachable again." {
		t.Fatalf("got %q", got)
	}
}

func TestRenderEscapesInterpolatedValues(t *testing.T) {
	hostile := `<b>x</b> & "y"`
	transitions := []Transition{
		{Kind: KindDown, Type: TransitionFired, Severity: SeverityCritical,
			Data: AlertData{Provider: ProviderClaude, Label: hostile, FailureCount: 3, LastFailSummary: hostile}},
		{Kind: KindDown, Type: TransitionFired, Severity: SeverityCritical,
			Data: AlertData{Provider: ProviderClaude, AuthIndex: hostile, CPAStatus: hostile}},
		{Kind: KindDown, Type: TransitionResolved, Data: AlertData{Provider: ProviderClaude, Label: hostile}},
		{Kind: KindFallback, Type: TransitionFired, Severity: SeverityWarning, Data: AlertData{Provider: ProviderClaude, Target: hostile}},
		{Kind: KindCPAUnreachable, Type: TransitionFired, Severity: SeverityCritical, Data: AlertData{LastError: hostile}},
		{Kind: KindCapacity, Type: TransitionFired, Severity: SeverityWarning, Data: AlertData{Provider: hostile, Total: 1}},
		{Kind: "custom", Key: hostile, Type: TransitionFired, Severity: SeverityWarning},
	}
	for _, lang := range []string{LanguageRU, LanguageEN} {
		for _, tr := range transitions {
			text := RenderTransition(lang, tr, msgNow, time.UTC).Text
			if strings.Contains(text, "<b>x</b>") || strings.Contains(text, `"y"`) || strings.Contains(text, " & ") {
				t.Errorf("%s %s: unescaped value in %q", lang, tr.Kind, text)
			}
			if !strings.Contains(text, "&lt;b&gt;x&lt;/b&gt; &amp; &quot;y&quot;") {
				t.Errorf("%s %s: escaped value missing in %q", lang, tr.Kind, text)
			}
		}
	}
}

func TestRenderTruncatesFailSummary(t *testing.T) {
	tr := Transition{Kind: KindDown, Type: TransitionFired, Severity: SeverityCritical,
		Data: AlertData{Provider: ProviderClaude, Label: "a", FailureCount: 3, LastFailSummary: strings.Repeat("Ж", 500)}}
	text := RenderTransition(LanguageRU, tr, msgNow, time.UTC).Text
	if strings.Count(text, "Ж") != maxFailSummaryRunes || !strings.Contains(text, "…") {
		t.Fatalf("summary not truncated: %d runes", strings.Count(text, "Ж"))
	}
}

func TestRenderTransportStatus(t *testing.T) {
	tr := Transition{Kind: KindDown, Type: TransitionFired, Severity: SeverityCritical,
		Data: AlertData{Provider: ProviderCodex, AuthIndex: "idx", FailureCount: 5}}
	if text := RenderTransition(LanguageRU, tr, msgNow, time.UTC).Text; !strings.Contains(text, "подписка idx") ||
		!strings.Contains(text, "5 ошибок подряд") || !strings.Contains(text, "ошибка соединения") {
		t.Fatalf("ru: %q", text)
	}
	if text := RenderTransition(LanguageEN, tr, msgNow, time.UTC).Text; !strings.Contains(text, "transport error") {
		t.Fatalf("en: %q", text)
	}
}

func TestRenderTimeFormatting(t *testing.T) {
	r := newRenderer(LanguageRU, msgNow, time.UTC)
	if got := r.at(msgNow.Add(30 * time.Hour)); got != "12.12 23:00 (через 30 ч)" {
		t.Fatalf("ru tomorrow = %q", got)
	}
	if got := r.at(msgNow.Add(20 * time.Second)); got != "17:00 (сейчас)" {
		t.Fatalf("ru now = %q", got)
	}
	if got := r.duration(72 * time.Hour); got != "3 д" {
		t.Fatalf("ru days = %q", got)
	}
	en := newRenderer(LanguageEN, msgNow, time.UTC)
	if got := en.at(msgNow.Add(30 * time.Hour)); got != "Dec 12 23:00 (in 30 h)" {
		t.Fatalf("en tomorrow = %q", got)
	}
	if got := en.duration(10 * time.Second); got != "&lt;1 min" {
		t.Fatalf("en short = %q", got)
	}
	// Times are shown in the given zone.
	moscow := time.FixedZone("MSK", 3*60*60)
	if got := newRenderer(LanguageRU, msgNow, moscow).clock(msgNow); got != "20:00" {
		t.Fatalf("zone clock = %q", got)
	}
}

func TestRuPlural(t *testing.T) {
	cases := map[int]string{0: "many", 1: "one", 2: "few", 4: "few", 5: "many", 11: "many", 12: "many", 14: "many", 21: "one", 22: "few", 111: "many"}
	for n, want := range cases {
		if got := ruPlural(n, "one", "few", "many"); got != want {
			t.Errorf("ruPlural(%d) = %s, want %s", n, got, want)
		}
	}
}

// assertTelegramHTML fails unless text is valid for Telegram's HTML parse
// mode as the templates use it: the only tags are <b> and </b>, and every
// "&" starts one of the entities escapeHTML produces. Telegram rejects the
// whole message otherwise.
func assertTelegramHTML(t *testing.T, text string) {
	t.Helper()
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '<':
			rest := text[i:]
			switch {
			case strings.HasPrefix(rest, "<b>"):
				i += len("<b>") - 1
			case strings.HasPrefix(rest, "</b>"):
				i += len("</b>") - 1
			default:
				t.Fatalf("bare %q at %d in %q", "<", i, text)
			}
		case '>':
			t.Fatalf("bare %q at %d in %q", ">", i, text)
		case '&':
			rest := text[i:]
			ok := false
			for _, entity := range []string{"&lt;", "&gt;", "&amp;", "&quot;"} {
				if strings.HasPrefix(rest, entity) {
					ok = true
					i += len(entity) - 1
					break
				}
			}
			if !ok {
				t.Fatalf("bare %q at %d in %q", "&", i, text)
			}
		}
	}
	if strings.Count(text, "<b>") != strings.Count(text, "</b>") {
		t.Fatalf("unbalanced <b> in %q", text)
	}
}

func TestRenderedMessagesAreValidTelegramHTML(t *testing.T) {
	hostile := `<1 & "x" >`
	now := msgNow
	var transitions []Transition
	for _, typ := range []string{TransitionFired, TransitionEscalated, TransitionDeescalated, TransitionResolved} {
		for _, data := range []AlertData{
			{},
			{Provider: ProviderClaude, Label: hostile, AuthIndex: hostile, FailureCount: 3, FirstFailureAtMS: ms(now),
				LastFailSummary: hostile, Removed: true},
			{Provider: ProviderClaude, Label: hostile, AuthIndex: hostile, FailureCount: 1, LastStatusCode: 401, CPAStatus: hostile},
			{Provider: ProviderCodex, Available: 0, Total: 2, NextResetAtMS: ms(now.Add(30 * time.Second))},
			{Provider: ProviderCodex, ETAAtMS: ms(now.Add(30 * time.Second)), HorizonHours: 12},
			{Provider: ProviderCodex, ETAAtMS: ms(now.Add(-time.Hour))},
			{Provider: ProviderClaude, Target: hostile, RequestCount: 1, StartedAtMS: ms(now), LastAtMS: ms(now)},
			{LastPollAtMS: ms(now.Add(-20 * time.Second)), LastError: hostile},
		} {
			for _, kind := range allKinds {
				transitions = append(transitions, Transition{Kind: kind, Key: kind, Type: typ, Severity: SeverityWarning, Data: data})
			}
			transitions = append(transitions, Transition{Kind: "custom", Key: hostile, Type: typ, Severity: SeverityCritical, Data: data})
		}
	}
	for _, lang := range []string{LanguageRU, LanguageEN} {
		for _, tr := range transitions {
			assertTelegramHTML(t, RenderTransition(lang, tr, now, time.UTC).Text)
		}
		assertTelegramHTML(t, RenderTest(lang, now, time.UTC).Text)
	}
}

func TestRenderDownWithCPAStatus(t *testing.T) {
	tr := Transition{Kind: KindDown, Type: TransitionFired, Severity: SeverityCritical,
		Data: AlertData{Provider: ProviderClaude, Label: "alice", CPAStatus: "unauthorized (refresh token invalid)"}}
	if text := RenderTransition(LanguageEN, tr, msgNow, time.UTC).Text; !strings.Contains(text, "subscription alice stopped answering. CPA status: unauthorized (refresh token invalid).") ||
		strings.Contains(text, "in a row") {
		t.Fatalf("en: %q", text)
	}
	if text := RenderTransition(LanguageRU, tr, msgNow, time.UTC).Text; !strings.Contains(text, "подписка alice не отвечает. Статус в CPA: unauthorized (refresh token invalid).") {
		t.Fatalf("ru: %q", text)
	}
	tr.Data.FailureCount, tr.Data.LastStatusCode, tr.Data.CPAStatus = 1, 403, "tos_violation"
	if text := RenderTransition(LanguageEN, tr, msgNow, time.UTC).Text; !strings.Contains(text, "1 failure in a row") ||
		!strings.HasSuffix(text, "CPA status: tos_violation.") {
		t.Fatalf("en with failures: %q", text)
	}
}
