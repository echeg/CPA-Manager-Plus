package model

// UsageExportSettings configures the built-in export of hourly per-key usage
// to an external billing receiver. It is stored as JSON under its own settings
// key; ServiceKey is persisted in the protected `enc:v1:` form whenever the
// repository holds a protector and is never returned by the HTTP API.
type UsageExportSettings struct {
	Enabled         bool   `json:"enabled"`
	ReceiverBaseURL string `json:"receiver_base_url"`
	ServiceKey      string `json:"service_key"`
	Source          string `json:"source"`
	IntervalMinutes int    `json:"interval_minutes"`
	UpdatedAtMS     int64  `json:"updated_at_ms,omitempty"`

	// ServiceKeyUnreadable is set on load when a stored service key exists but
	// cannot be decrypted (for example after the data key changed). ServiceKey
	// is empty in that case. It is never persisted.
	ServiceKeyUnreadable bool `json:"-"`
}
