package alerting

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Message languages.
const (
	LanguageRU = "ru"
	LanguageEN = "en"
)

// Message is one notification. Text is Telegram HTML: every interpolated
// value is escaped, only the template adds tags.
type Message struct {
	Text string
}

// maxFailSummaryRunes bounds the upstream fail summary quoted in a message.
const maxFailSummaryRunes = 200

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// escapeHTML escapes a value for Telegram's HTML parse mode.
func escapeHTML(value string) string { return htmlEscaper.Replace(value) }

// RenderTransition renders a transition in the given language. Times are shown
// in loc (the server's local zone when nil), with a relative part computed
// from now. An unknown language falls back to Russian, the default.
func RenderTransition(lang string, t Transition, now time.Time, loc *time.Location) Message {
	r := newRenderer(lang, now, loc)
	var text string
	switch t.Kind {
	case KindDown:
		text = r.down(t)
	case KindCapacity:
		text = r.capacity(t)
	case KindForecast:
		text = r.forecast(t)
	case KindFallback:
		text = r.fallback(t)
	case KindCPAUnreachable:
		text = r.cpaUnreachable(t)
	default:
		text = r.generic(t)
	}
	return Message{Text: text}
}

// RenderTest renders the "Send test" message.
func RenderTest(lang string, now time.Time, loc *time.Location) Message {
	r := newRenderer(lang, now, loc)
	at := r.clock(now)
	if r.ru {
		return Message{Text: "🧪 <b>CPA Manager Plus</b>: тестовое сообщение (" + at + "). Уведомления работают."}
	}
	return Message{Text: "🧪 <b>CPA Manager Plus</b>: test message (" + at + "). Alerts are working."}
}

type renderer struct {
	ru  bool
	now time.Time
	loc *time.Location
}

func newRenderer(lang string, now time.Time, loc *time.Location) renderer {
	if loc == nil {
		loc = time.Local
	}
	return renderer{ru: !strings.EqualFold(strings.TrimSpace(lang), LanguageEN), now: now, loc: loc}
}

func (r renderer) pick(ru, en string) string {
	if r.ru {
		return ru
	}
	return en
}

func (r renderer) down(t Transition) string {
	d := t.Data
	name := d.Label
	if name == "" {
		name = d.AuthIndex
	}
	head := providerHead(t, d.Provider)
	if t.Type == TransitionResolved {
		if d.Removed {
			return head + r.pick(
				"подписка "+escapeHTML(name)+" отключена или удалена в CPA.",
				"subscription "+escapeHTML(name)+" was disabled or removed in CPA.",
			)
		}
		return head + r.pick(
			"подписка "+escapeHTML(name)+" снова отвечает.",
			"subscription "+escapeHTML(name)+" is answering again.",
		)
	}
	var b strings.Builder
	b.WriteString(head)
	b.WriteString(r.pick("подписка "+escapeHTML(name)+" не отвечает.", "subscription "+escapeHTML(name)+" stopped answering."))
	if d.FailureCount > 0 {
		b.WriteString(" ")
		if r.ru {
			b.WriteString(strconv.Itoa(d.FailureCount) + " " + ruPlural(d.FailureCount, "ошибка", "ошибки", "ошибок") + " подряд")
		} else {
			b.WriteString(strconv.Itoa(d.FailureCount) + " " + enPlural(d.FailureCount, "failure", "failures") + " in a row")
		}
		if d.FirstFailureAtMS > 0 {
			first := time.UnixMilli(d.FirstFailureAtMS)
			b.WriteString(r.pick(" с ", " since ") + r.at(first))
		}
		b.WriteString(". ")
		b.WriteString(r.pick("Последняя: ", "Last: ") + r.statusText(d.LastStatusCode))
		if summary := truncateRunes(strings.TrimSpace(d.LastFailSummary), maxFailSummaryRunes); summary != "" {
			b.WriteString(" — " + escapeHTML(summary))
		}
		b.WriteString(".")
	}
	if status := truncateRunes(strings.TrimSpace(d.CPAStatus), maxFailSummaryRunes); status != "" {
		b.WriteString(r.pick(" Статус в CPA: ", " CPA status: ") + escapeHTML(status) + ".")
	}
	return b.String()
}

func (r renderer) capacity(t Transition) string {
	d := t.Data
	head := providerHead(t, d.Provider)
	if t.Type == TransitionResolved {
		if d.Total <= 0 {
			return head + r.pick("в пуле не осталось включённых подписок.", "no enabled subscriptions left in the pool.")
		}
		return head + r.availableOf(d.Available, d.Total, true) + "."
	}
	if t.Type == TransitionDeescalated {
		if r.ru {
			return head + "снова " + ruPlural(d.Available, "доступна", "доступны", "доступно") + " " +
				strconv.Itoa(d.Available) + " из " + strconv.Itoa(d.Total) + "."
		}
		return head + strconv.Itoa(d.Available) + " of " + strconv.Itoa(d.Total) + " available again."
	}
	text := head + r.availableOf(d.Available, d.Total, true) + "."
	if d.NextResetAtMS > 0 {
		text += r.pick(" Ближайший сброс ", " Next reset ") + r.at(time.UnixMilli(d.NextResetAtMS)) + "."
	}
	return text
}

// availableOf renders "доступно N из M подписок" / "N of M subscriptions available".
func (r renderer) availableOf(available, total int, withNoun bool) string {
	if r.ru {
		text := ruPlural(available, "доступна", "доступны", "доступно") + " " + strconv.Itoa(available) + " из " + strconv.Itoa(total)
		if withNoun {
			text += " " + ruPlural(total, "подписки", "подписок", "подписок")
		}
		return text
	}
	text := strconv.Itoa(available) + " of " + strconv.Itoa(total)
	if withNoun {
		text += " " + enPlural(total, "subscription", "subscriptions")
	}
	return text + " available"
}

func (r renderer) forecast(t Transition) string {
	d := t.Data
	head := providerHead(t, d.Provider)
	if t.Type == TransitionResolved {
		if d.HorizonHours > 0 {
			return head + r.pick(
				fmt.Sprintf("прогноз снят — пула хватит дольше %d ч.", d.HorizonHours),
				fmt.Sprintf("forecast cleared — the pool lasts beyond %d h.", d.HorizonHours),
			)
		}
		return head + r.pick("прогноз исчерпания снят.", "exhaustion forecast cleared.")
	}
	var b strings.Builder
	b.WriteString(head)
	switch eta := time.UnixMilli(d.ETAAtMS); {
	case d.ETAAtMS > 0 && !eta.After(r.now):
		// Delivered late, or the pool is already empty: "in ~N" would
		// point to a time that has passed.
		b.WriteString(r.pick(
			"по прогнозу пул подписок закончился к "+r.clock(eta)+".",
			"subscription pool was forecast to run out by "+r.clock(eta)+".",
		))
	case d.ETAAtMS > 0:
		b.WriteString(r.pick(
			"пул подписок закончится через ~"+r.duration(eta.Sub(r.now))+" (к "+r.clock(eta)+").",
			"subscription pool runs out in ~"+r.duration(eta.Sub(r.now))+" (by "+r.clock(eta)+").",
		))
	default:
		b.WriteString(r.pick("пул подписок скоро закончится.", "subscription pool is about to run out."))
	}
	b.WriteString(r.pick(" Осталось ", " Remaining ") + formatPercent(d.RemainingPercent) + "%")
	b.WriteString(r.pick(", расход ", ", burn ") + formatPercent(d.BurnPerHour) + r.pick("%/ч.", "%/h."))
	return b.String()
}

func (r renderer) fallback(t Transition) string {
	d := t.Data
	head := providerHead(t, d.Provider)
	target := escapeHTML(d.Target)
	if t.Type == TransitionResolved {
		text := head + r.pick("фолбэк завершён", "fallback ended")
		if d.RequestCount > 0 || d.StartedAtMS > 0 {
			count := strconv.Itoa(d.RequestCount) + " " + r.pick(
				ruPlural(d.RequestCount, "запрос", "запроса", "запросов"),
				enPlural(d.RequestCount, "request", "requests"),
			)
			text += ": " + count
			if d.StartedAtMS > 0 && d.LastAtMS >= d.StartedAtMS {
				span := time.Duration(d.LastAtMS-d.StartedAtMS) * time.Millisecond
				text += r.pick(" за ", " over ") + r.duration(span)
			}
		}
		return text + "."
	}
	if target == "" {
		target = r.pick("API-ключ", "API key")
	}
	return head + r.pick(
		"запросы идут через фолбэк: "+target+".",
		"requests are going to the fallback: "+target+".",
	)
}

func (r renderer) cpaUnreachable(t Transition) string {
	d := t.Data
	if t.Type == TransitionResolved {
		return "✅ " + r.pick("CPA снова доступен.", "CPA is reachable again.")
	}
	text := severityEmoji(t.Severity) + " " + r.pick("CPA недоступен", "CPA is unreachable")
	if d.LastPollAtMS > 0 {
		text += r.pick(", последний успешный опрос ", ", last successful poll ") + r.at(time.UnixMilli(d.LastPollAtMS))
	}
	text += "."
	if d.LastError != "" {
		text += r.pick(" Ошибка: ", " Error: ") + escapeHTML(d.LastError) + "."
	}
	return text
}

func (r renderer) generic(t Transition) string {
	head := severityEmoji(t.Severity) + " "
	if t.Type == TransitionResolved {
		head = "✅ "
	}
	return head + escapeHTML(t.Key) + ": " + escapeHTML(t.Type) + "."
}

// providerHead renders the "🔴 <b>Claude</b>: " prefix.
func providerHead(t Transition, provider string) string {
	emoji := severityEmoji(t.Severity)
	if t.Type == TransitionResolved {
		emoji = "✅"
	}
	return emoji + " <b>" + escapeHTML(providerName(provider)) + "</b>: "
}

func providerName(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderClaude:
		return "Claude"
	case ProviderCodex:
		return "Codex"
	case "":
		return "CPA"
	default:
		return provider
	}
}

func severityEmoji(severity string) string {
	switch severity {
	case SeverityCritical:
		return "🔴"
	case SeverityWarning:
		return "🟡"
	default:
		return "ℹ️"
	}
}

func (r renderer) statusText(code int) string {
	if code <= 0 {
		return r.pick("ошибка соединения", "transport error")
	}
	return "HTTP " + strconv.Itoa(code)
}

// at renders an absolute time with a relative part: "23:00 (через 6 ч)".
func (r renderer) at(t time.Time) string {
	delta := t.Sub(r.now)
	var rel string
	switch {
	case delta >= time.Minute:
		rel = r.pick("через ", "in ") + r.duration(delta)
	case delta <= -time.Minute:
		rel = r.duration(-delta) + r.pick(" назад", " ago")
	default:
		rel = r.pick("сейчас", "now")
	}
	return r.clock(t) + " (" + rel + ")"
}

// clock renders a time of day, with the date when it is not today.
func (r renderer) clock(t time.Time) string {
	local := t.In(r.loc)
	now := r.now.In(r.loc)
	if local.Year() == now.Year() && local.YearDay() == now.YearDay() {
		return local.Format("15:04")
	}
	if r.ru {
		return local.Format("02.01 15:04")
	}
	return local.Format("Jan 2 15:04")
}

// duration renders a coarse duration as Telegram HTML: minutes under an
// hour, rounded hours under two days, then days.
func (r renderer) duration(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Minute:
		// "<" must be an entity: Telegram rejects the whole message on a
		// bare "<1", and the queue would retry it for 24 h.
		return r.pick("&lt;1 мин", "&lt;1 min")
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + r.pick(" мин", " min")
	case d < 48*time.Hour:
		return strconv.Itoa(int(math.Round(d.Hours()))) + r.pick(" ч", " h")
	default:
		return strconv.Itoa(int(math.Round(d.Hours()/24))) + r.pick(" д", " d")
	}
}

func formatPercent(value float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "?"
	}
	return strconv.FormatFloat(math.Round(value*10)/10, 'f', -1, 64)
}

// ruPlural picks the Russian form for n: one (1, 21), few (2-4, 22-24), many.
func ruPlural(n int, one, few, many string) string {
	if n < 0 {
		n = -n
	}
	mod100 := n % 100
	mod10 := n % 10
	switch {
	case mod100 >= 11 && mod100 <= 14:
		return many
	case mod10 == 1:
		return one
	case mod10 >= 2 && mod10 <= 4:
		return few
	default:
		return many
	}
}

func enPlural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "…"
}
