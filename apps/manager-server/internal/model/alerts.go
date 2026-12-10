package model

// AlertSettings configures the Telegram alerts of subscription health, pool
// capacity, forecast and fallback. It is stored as JSON under its own settings
// key; BotToken is persisted in the protected `enc:v1:` form whenever the
// repository holds a protector and is never returned by the HTTP API.
//
// A save always writes every field, so a stored row carries explicit values;
// the defaults apply only while no row exists.
type AlertSettings struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
	// Language selects the message templates: "ru" or "en".
	Language string `json:"language"`
	// CapacityThreshold is the number of available subscriptions per provider
	// at or below which the capacity warning fires.
	CapacityThreshold int `json:"capacity_threshold"`
	// ForecastHorizonHours is how far ahead a forecast pool exhaustion fires.
	ForecastHorizonHours int `json:"forecast_horizon_hours"`
	// DownAfterMinutes is how long a credential must fail without a success
	// before it is reported down.
	DownAfterMinutes int `json:"down_after_minutes"`
	// FallbackQuietMinutes closes a fallback episode after that many minutes
	// without fallback traffic.
	FallbackQuietMinutes int              `json:"fallback_quiet_minutes"`
	Kinds                AlertKindToggles `json:"kinds"`
	UpdatedAtMS          int64            `json:"updated_at_ms,omitempty"`
	// Revision grows by one with every save. A save based on an older
	// revision is refused, so a stale form cannot write old values back.
	Revision int64 `json:"revision,omitempty"`

	// BotTokenUnreadable is set on load when a stored bot token exists but
	// cannot be decrypted (for example after the data key changed). BotToken
	// is empty in that case. It is never persisted.
	BotTokenUnreadable bool `json:"-"`
	// UnreadableBotToken is the stored, still encrypted form of such a token.
	// A save with an empty BotToken writes it back unchanged, so saving other
	// settings never destroys a token the original data key could still
	// decrypt. It is never returned by the API.
	UnreadableBotToken string `json:"-"`
}

// AlertKindToggles switches each alert kind on or off.
type AlertKindToggles struct {
	Down           bool `json:"down"`
	Capacity       bool `json:"capacity"`
	Forecast       bool `json:"forecast"`
	Fallback       bool `json:"fallback"`
	CPAUnreachable bool `json:"cpa_unreachable"`
}
