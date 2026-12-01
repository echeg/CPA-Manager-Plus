package usageexport

import (
	"context"
	"errors"
	"net/url"
	"strings"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

const (
	// defaultIntervalMinutes is the schedule when none was chosen.
	defaultIntervalMinutes = 5
	// minIntervalMinutes and maxIntervalMinutes bound the schedule.
	minIntervalMinutes = 1
	maxIntervalMinutes = 60
)

// Error codes of a rejected settings save. The HTTP layer answers 400 with the
// code and the message.
const (
	CodeReceiverURLInvalid               = "receiver_url_invalid"
	CodeSourceInvalid                    = "source_invalid"
	CodeIntervalInvalid                  = "interval_invalid"
	CodeServiceKeyRequired               = "service_key_required"
	CodeServiceKeyRequiredForNewReceiver = "service_key_required_for_new_receiver"
	CodeServiceKeyConflict               = "service_key_conflict"
)

var (
	// ErrIntervalInvalid rejects an interval outside 1..60 minutes.
	ErrIntervalInvalid = errors.New("the interval must be between 1 and 60 minutes")
	// ErrSourceRequired rejects enabling the export without a source name.
	ErrSourceRequired = errors.New("the source is required to enable the export")
	// ErrServiceKeyRequiredForNewReceiver rejects keeping the stored service
	// key for a receiver on another origin: the key is only ever sent to the
	// origin it was entered for.
	ErrServiceKeyRequiredForNewReceiver = errors.New("the receiver address changed: enter the service key again or clear it")
	// ErrServiceKeyConflict rejects a save that both sets and clears the key.
	ErrServiceKeyConflict = errors.New("a new service key and clearing the service key cannot be combined")
	// ErrSettingsChanged rejects a save based on settings that were changed
	// since they were read: the save would write the old values back.
	ErrSettingsChanged = errors.New("the settings were changed since they were loaded: review them and save again")
)

// SettingsError is a rejected settings save. Code is stable for clients;
// the message is the wrapped error's text.
type SettingsError struct {
	Code string
	Err  error
}

func (e *SettingsError) Error() string { return e.Err.Error() }
func (e *SettingsError) Unwrap() error { return e.Err }

func settingsError(code string, err error) error {
	return &SettingsError{Code: code, Err: err}
}

// settingsStore is the persistence the service needs; setting.Repository
// implements it.
type settingsStore interface {
	LoadUsageExportSettings(ctx context.Context) (appmodel.UsageExportSettings, bool, error)
	SaveUsageExportSettings(ctx context.Context, settings appmodel.UsageExportSettings) error
	LoadUsageExportState(ctx context.Context) ([]byte, error)
	SaveUsageExportState(ctx context.Context, data []byte) error
}

// SettingsInput is the body of a settings save. An empty ServiceKey keeps the
// stored key; ClearServiceKey removes it. A nil IntervalMinutes means the
// default interval. Revision is the revision the change is based on; when
// set, the save is refused with ErrSettingsChanged unless it is still the
// stored one.
type SettingsInput struct {
	Enabled         bool   `json:"enabled"`
	ReceiverBaseURL string `json:"receiver_base_url"`
	ServiceKey      string `json:"service_key"`
	ClearServiceKey bool   `json:"clear_service_key"`
	Source          string `json:"source"`
	IntervalMinutes *int   `json:"interval_minutes"`
	Revision        *int64 `json:"revision"`
}

// SettingsView is the public form of the settings. It never carries the key.
// Revision changes with every save; a save passes it back.
type SettingsView struct {
	Enabled              bool   `json:"enabled"`
	ReceiverBaseURL      string `json:"receiver_base_url"`
	ServiceKeyConfigured bool   `json:"service_key_configured"`
	ServiceKeyUnreadable bool   `json:"service_key_unreadable"`
	Source               string `json:"source"`
	IntervalMinutes      int    `json:"interval_minutes"`
	Revision             int64  `json:"revision"`
}

// viewSettings builds the public view of stored settings.
func viewSettings(s appmodel.UsageExportSettings) SettingsView {
	return SettingsView{
		Enabled:              s.Enabled,
		ReceiverBaseURL:      s.ReceiverBaseURL,
		ServiceKeyConfigured: strings.TrimSpace(s.ServiceKey) != "",
		ServiceKeyUnreadable: s.ServiceKeyUnreadable,
		Source:               s.Source,
		IntervalMinutes:      effectiveInterval(s.IntervalMinutes),
		Revision:             s.Revision,
	}
}

// effectiveInterval maps an unset or out-of-range stored interval to the
// default, so a hand-edited row cannot stall or flood the schedule.
func effectiveInterval(minutes int) int {
	if minutes < minIntervalMinutes || minutes > maxIntervalMinutes {
		return defaultIntervalMinutes
	}
	return minutes
}

// receiverOrigin returns scheme://host[:port] of a normalized base URL, or ""
// when the URL is empty or invalid.
func receiverOrigin(baseURL string) string {
	if strings.TrimSpace(baseURL) == "" {
		return ""
	}
	normalized, err := normalizeReceiverBaseURL(baseURL)
	if err != nil {
		return ""
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// mergeSettings applies a save request to the stored settings and validates
// the result. A disabled export may be saved partially filled, but every
// non-empty field must be valid; enabling needs a URL, a key and a source.
//
// The stored key is kept when no key is submitted, except when the receiver
// origin (scheme, host, port) changes: then the request must carry a key or
// clear it, so a key is never sent to an origin it was not entered for. A
// changed path on the same origin keeps the key.
func mergeSettings(stored appmodel.UsageExportSettings, in SettingsInput) (appmodel.UsageExportSettings, error) {
	out := appmodel.UsageExportSettings{Enabled: in.Enabled}

	if raw := strings.TrimSpace(in.ReceiverBaseURL); raw != "" {
		normalized, err := normalizeReceiverBaseURL(raw)
		if err != nil {
			return appmodel.UsageExportSettings{}, settingsError(CodeReceiverURLInvalid, err)
		}
		out.ReceiverBaseURL = normalized
	}

	if source := strings.TrimSpace(in.Source); source != "" {
		if err := validateSource(source); err != nil {
			return appmodel.UsageExportSettings{}, settingsError(CodeSourceInvalid, err)
		}
		out.Source = source
	}

	out.IntervalMinutes = defaultIntervalMinutes
	if in.IntervalMinutes != nil {
		minutes := *in.IntervalMinutes
		if minutes < minIntervalMinutes || minutes > maxIntervalMinutes {
			return appmodel.UsageExportSettings{}, settingsError(CodeIntervalInvalid, ErrIntervalInvalid)
		}
		out.IntervalMinutes = minutes
	}

	submitted := strings.TrimSpace(in.ServiceKey)
	switch {
	case submitted != "" && in.ClearServiceKey:
		return appmodel.UsageExportSettings{}, settingsError(CodeServiceKeyConflict, ErrServiceKeyConflict)
	case in.ClearServiceKey:
		out.ServiceKey = ""
	case submitted != "":
		out.ServiceKey = submitted
	default:
		// Keep the stored key, also one that cannot be decrypted now: its
		// ciphertext is written back, so restoring the data key recovers it.
		out.ServiceKey = stored.ServiceKey
		out.UnreadableServiceKey = stored.UnreadableServiceKey
		out.ServiceKeyUnreadable = stored.ServiceKeyUnreadable
		hasStoredKey := strings.TrimSpace(stored.ServiceKey) != "" || stored.UnreadableServiceKey != ""
		if hasStoredKey && out.ReceiverBaseURL != "" &&
			receiverOrigin(out.ReceiverBaseURL) != receiverOrigin(stored.ReceiverBaseURL) {
			return appmodel.UsageExportSettings{}, settingsError(CodeServiceKeyRequiredForNewReceiver, ErrServiceKeyRequiredForNewReceiver)
		}
	}

	if out.Enabled {
		if out.ReceiverBaseURL == "" {
			return appmodel.UsageExportSettings{}, settingsError(CodeReceiverURLInvalid, ErrReceiverURLRequired)
		}
		if strings.TrimSpace(out.ServiceKey) == "" {
			return appmodel.UsageExportSettings{}, settingsError(CodeServiceKeyRequired, ErrServiceKeyRequired)
		}
		if out.Source == "" {
			return appmodel.UsageExportSettings{}, settingsError(CodeSourceInvalid, ErrSourceRequired)
		}
	}
	return out, nil
}
