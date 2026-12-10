package alerting

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

// Settings bounds and defaults.
const (
	defaultCapacityThreshold = 1
	minCapacityThreshold     = 0
	maxCapacityThreshold     = 50

	defaultForecastHorizonHours = 12
	minForecastHorizonHours     = 1
	maxForecastHorizonHours     = 72

	defaultDownAfterMinutes = 5
	minDownAfterMinutes     = 1
	maxDownAfterMinutes     = 60

	defaultFallbackQuietMinutes = 15
	minFallbackQuietMinutes     = 1
	maxFallbackQuietMinutes     = 240

	defaultLanguage = LanguageRU

	// maxBotTokenLength bounds a submitted token; real tokens are ~46 chars.
	maxBotTokenLength = 256
)

// Error codes of a rejected settings save. The HTTP layer answers 400 with the
// code and the message.
const (
	CodeBotTokenInvalid          = "bot_token_invalid"
	CodeBotTokenRequired         = "bot_token_required"
	CodeBotTokenUnreadable       = "bot_token_unreadable"
	CodeBotTokenConflict         = "bot_token_conflict"
	CodeChatIDInvalid            = "chat_id_invalid"
	CodeChatIDRequired           = "chat_id_required"
	CodeLanguageInvalid          = "language_invalid"
	CodeCapacityThresholdInvalid = "capacity_threshold_invalid"
	CodeForecastHorizonInvalid   = "forecast_horizon_invalid"
	CodeDownAfterInvalid         = "down_after_invalid"
	CodeFallbackQuietInvalid     = "fallback_quiet_invalid"
)

var (
	// ErrBotTokenInvalid rejects a token that is not shaped like a Telegram
	// bot token. The token becomes part of the request path, so nothing else
	// may pass. The message never echoes the token.
	ErrBotTokenInvalid = errors.New("the bot token must look like 123456:ABC-def_ghi")
	// ErrBotTokenRequired rejects enabling alerts without a bot token.
	ErrBotTokenRequired = errors.New("a bot token is required to enable alerts")
	// ErrBotTokenUnreadable rejects enabling alerts while the stored token
	// cannot be decrypted with the current data key.
	ErrBotTokenUnreadable = errors.New("the stored bot token cannot be decrypted: enter it again to enable alerts")
	// ErrBotTokenConflict rejects a save that both sets and clears the token.
	ErrBotTokenConflict = errors.New("a new bot token and clearing the bot token cannot be combined")
	// ErrChatIDInvalid rejects a chat id that is neither a number nor a
	// @channel username.
	ErrChatIDInvalid = errors.New("the chat id must be a number such as -1001234567890 or a @channel username")
	// ErrChatIDRequired rejects enabling alerts without a chat id.
	ErrChatIDRequired = errors.New("a chat id is required to enable alerts")
	// ErrLanguageInvalid rejects a message language other than ru or en.
	ErrLanguageInvalid = errors.New("the message language must be ru or en")
	// ErrCapacityThresholdInvalid rejects a threshold outside 0..50.
	ErrCapacityThresholdInvalid = fmt.Errorf("the capacity threshold must be between %d and %d", minCapacityThreshold, maxCapacityThreshold)
	// ErrForecastHorizonInvalid rejects a horizon outside 1..72 hours.
	ErrForecastHorizonInvalid = fmt.Errorf("the forecast horizon must be between %d and %d hours", minForecastHorizonHours, maxForecastHorizonHours)
	// ErrDownAfterInvalid rejects a down delay outside 1..60 minutes.
	ErrDownAfterInvalid = fmt.Errorf("the down delay must be between %d and %d minutes", minDownAfterMinutes, maxDownAfterMinutes)
	// ErrFallbackQuietInvalid rejects a quiet window outside 1..240 minutes.
	ErrFallbackQuietInvalid = fmt.Errorf("the fallback quiet window must be between %d and %d minutes", minFallbackQuietMinutes, maxFallbackQuietMinutes)
	// ErrSettingsChanged rejects a save based on settings that were changed
	// since they were read: the save would write the old values back.
	ErrSettingsChanged = errors.New("the settings were changed since they were loaded: review them and save again")
)

var (
	botTokenPattern = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)
	chatIDPattern   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{5,32})$`)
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

// settingsStore is the settings persistence the service needs;
// setting.Repository implements it.
type settingsStore interface {
	LoadAlertSettings(ctx context.Context) (appmodel.AlertSettings, bool, error)
	SaveAlertSettings(ctx context.Context, settings appmodel.AlertSettings) error
}

// KindTogglesInput switches alert kinds in a save. A nil field means on.
type KindTogglesInput struct {
	Down           *bool `json:"down"`
	Capacity       *bool `json:"capacity"`
	Forecast       *bool `json:"forecast"`
	Fallback       *bool `json:"fallback"`
	CPAUnreachable *bool `json:"cpa_unreachable"`
}

// SettingsInput is the body of a settings save. An empty BotToken keeps the
// stored token; ClearBotToken removes it. A nil number means its default, an
// empty language means ru. Revision is the revision the change is based on;
// when set, the save is refused with ErrSettingsChanged unless it is still
// the stored one.
type SettingsInput struct {
	Enabled              bool              `json:"enabled"`
	BotToken             string            `json:"bot_token"`
	ClearBotToken        bool              `json:"clear_bot_token"`
	ChatID               string            `json:"chat_id"`
	Language             string            `json:"language"`
	CapacityThreshold    *int              `json:"capacity_threshold"`
	ForecastHorizonHours *int              `json:"forecast_horizon_hours"`
	DownAfterMinutes     *int              `json:"down_after_minutes"`
	FallbackQuietMinutes *int              `json:"fallback_quiet_minutes"`
	Kinds                *KindTogglesInput `json:"kinds"`
	Revision             *int64            `json:"revision"`
}

// SettingsView is the public form of the settings. It never carries the
// token. Revision changes with every save; a save passes it back.
type SettingsView struct {
	Enabled              bool                      `json:"enabled"`
	BotTokenConfigured   bool                      `json:"bot_token_configured"`
	BotTokenUnreadable   bool                      `json:"bot_token_unreadable"`
	ChatID               string                    `json:"chat_id"`
	Language             string                    `json:"language"`
	CapacityThreshold    int                       `json:"capacity_threshold"`
	ForecastHorizonHours int                       `json:"forecast_horizon_hours"`
	DownAfterMinutes     int                       `json:"down_after_minutes"`
	FallbackQuietMinutes int                       `json:"fallback_quiet_minutes"`
	Kinds                appmodel.AlertKindToggles `json:"kinds"`
	Revision             int64                     `json:"revision"`
}

// defaultSettings are the settings while none were saved: disabled, every
// kind on.
func defaultSettings() appmodel.AlertSettings {
	return appmodel.AlertSettings{
		Language:             defaultLanguage,
		CapacityThreshold:    defaultCapacityThreshold,
		ForecastHorizonHours: defaultForecastHorizonHours,
		DownAfterMinutes:     defaultDownAfterMinutes,
		FallbackQuietMinutes: defaultFallbackQuietMinutes,
		Kinds: appmodel.AlertKindToggles{
			Down: true, Capacity: true, Forecast: true, Fallback: true, CPAUnreachable: true,
		},
	}
}

// normalizeStored maps an unset or out-of-range stored value to its default,
// so a hand-edited row cannot stall or flood the detectors.
func normalizeStored(s appmodel.AlertSettings) appmodel.AlertSettings {
	if s.Language != LanguageRU && s.Language != LanguageEN {
		s.Language = defaultLanguage
	}
	s.CapacityThreshold = inBounds(s.CapacityThreshold, minCapacityThreshold, maxCapacityThreshold, defaultCapacityThreshold)
	s.ForecastHorizonHours = inBounds(s.ForecastHorizonHours, minForecastHorizonHours, maxForecastHorizonHours, defaultForecastHorizonHours)
	s.DownAfterMinutes = inBounds(s.DownAfterMinutes, minDownAfterMinutes, maxDownAfterMinutes, defaultDownAfterMinutes)
	s.FallbackQuietMinutes = inBounds(s.FallbackQuietMinutes, minFallbackQuietMinutes, maxFallbackQuietMinutes, defaultFallbackQuietMinutes)
	return s
}

func inBounds(value, low, high, fallback int) int {
	if value < low || value > high {
		return fallback
	}
	return value
}

// loadSettings returns the stored settings, normalized, or the defaults when
// none were saved yet.
func loadSettings(ctx context.Context, store settingsStore) (appmodel.AlertSettings, error) {
	settings, ok, err := store.LoadAlertSettings(ctx)
	if err != nil {
		return appmodel.AlertSettings{}, fmt.Errorf("loading the alert settings: %w", err)
	}
	if !ok {
		return defaultSettings(), nil
	}
	return normalizeStored(settings), nil
}

// saveSettings merges a settings change into the stored settings, validates
// and saves the result, and returns what was saved. A rejected change is a
// *SettingsError; a change based on an older revision than the stored one is
// ErrSettingsChanged. Callers serialize saves.
func saveSettings(ctx context.Context, store settingsStore, in SettingsInput) (appmodel.AlertSettings, error) {
	stored, err := loadSettings(ctx, store)
	if err != nil {
		return appmodel.AlertSettings{}, err
	}
	// The change carries every field, so one made over settings that were
	// changed meanwhile would silently write the old values back.
	if in.Revision != nil && *in.Revision != stored.Revision {
		return appmodel.AlertSettings{}, ErrSettingsChanged
	}
	merged, err := mergeSettings(stored, in)
	if err != nil {
		return appmodel.AlertSettings{}, err
	}
	merged.Revision = stored.Revision + 1
	if err := store.SaveAlertSettings(ctx, merged); err != nil {
		return appmodel.AlertSettings{}, fmt.Errorf("saving the alert settings: %w", err)
	}
	return merged, nil
}

// viewSettings builds the public view of stored settings.
func viewSettings(s appmodel.AlertSettings) SettingsView {
	return SettingsView{
		Enabled:              s.Enabled,
		BotTokenConfigured:   strings.TrimSpace(s.BotToken) != "",
		BotTokenUnreadable:   s.BotTokenUnreadable,
		ChatID:               s.ChatID,
		Language:             s.Language,
		CapacityThreshold:    s.CapacityThreshold,
		ForecastHorizonHours: s.ForecastHorizonHours,
		DownAfterMinutes:     s.DownAfterMinutes,
		FallbackQuietMinutes: s.FallbackQuietMinutes,
		Kinds:                s.Kinds,
		Revision:             s.Revision,
	}
}

// mergeSettings applies a save request to the stored settings and validates
// the result. Disabled alerts may be saved partially filled, but every
// non-empty field must be valid; enabling needs a readable token and a chat
// id.
func mergeSettings(stored appmodel.AlertSettings, in SettingsInput) (appmodel.AlertSettings, error) {
	out := appmodel.AlertSettings{Enabled: in.Enabled}

	if chatID := strings.TrimSpace(in.ChatID); chatID != "" {
		if !chatIDPattern.MatchString(chatID) {
			return appmodel.AlertSettings{}, settingsError(CodeChatIDInvalid, ErrChatIDInvalid)
		}
		out.ChatID = chatID
	}

	switch lang := strings.ToLower(strings.TrimSpace(in.Language)); lang {
	case "":
		out.Language = defaultLanguage
	case LanguageRU, LanguageEN:
		out.Language = lang
	default:
		return appmodel.AlertSettings{}, settingsError(CodeLanguageInvalid, ErrLanguageInvalid)
	}

	bounds := []struct {
		in                  *int
		out                 *int
		low, high, fallback int
		code                string
		err                 error
	}{
		{in.CapacityThreshold, &out.CapacityThreshold, minCapacityThreshold, maxCapacityThreshold, defaultCapacityThreshold, CodeCapacityThresholdInvalid, ErrCapacityThresholdInvalid},
		{in.ForecastHorizonHours, &out.ForecastHorizonHours, minForecastHorizonHours, maxForecastHorizonHours, defaultForecastHorizonHours, CodeForecastHorizonInvalid, ErrForecastHorizonInvalid},
		{in.DownAfterMinutes, &out.DownAfterMinutes, minDownAfterMinutes, maxDownAfterMinutes, defaultDownAfterMinutes, CodeDownAfterInvalid, ErrDownAfterInvalid},
		{in.FallbackQuietMinutes, &out.FallbackQuietMinutes, minFallbackQuietMinutes, maxFallbackQuietMinutes, defaultFallbackQuietMinutes, CodeFallbackQuietInvalid, ErrFallbackQuietInvalid},
	}
	for _, b := range bounds {
		*b.out = b.fallback
		if b.in == nil {
			continue
		}
		if *b.in < b.low || *b.in > b.high {
			return appmodel.AlertSettings{}, settingsError(b.code, b.err)
		}
		*b.out = *b.in
	}

	out.Kinds = defaultSettings().Kinds
	if k := in.Kinds; k != nil {
		out.Kinds = appmodel.AlertKindToggles{
			Down:           boolOr(k.Down, true),
			Capacity:       boolOr(k.Capacity, true),
			Forecast:       boolOr(k.Forecast, true),
			Fallback:       boolOr(k.Fallback, true),
			CPAUnreachable: boolOr(k.CPAUnreachable, true),
		}
	}

	submitted := strings.TrimSpace(in.BotToken)
	switch {
	case submitted != "" && in.ClearBotToken:
		return appmodel.AlertSettings{}, settingsError(CodeBotTokenConflict, ErrBotTokenConflict)
	case in.ClearBotToken:
		out.BotToken = ""
	case submitted != "":
		if len(submitted) > maxBotTokenLength || !botTokenPattern.MatchString(submitted) {
			return appmodel.AlertSettings{}, settingsError(CodeBotTokenInvalid, ErrBotTokenInvalid)
		}
		out.BotToken = submitted
	default:
		// Keep the stored token, also one that cannot be decrypted now: its
		// ciphertext is written back, so restoring the data key recovers it.
		out.BotToken = stored.BotToken
		out.UnreadableBotToken = stored.UnreadableBotToken
		out.BotTokenUnreadable = stored.BotTokenUnreadable
	}

	if out.Enabled {
		if strings.TrimSpace(out.BotToken) == "" {
			if out.BotTokenUnreadable {
				return appmodel.AlertSettings{}, settingsError(CodeBotTokenUnreadable, ErrBotTokenUnreadable)
			}
			return appmodel.AlertSettings{}, settingsError(CodeBotTokenRequired, ErrBotTokenRequired)
		}
		if out.ChatID == "" {
			return appmodel.AlertSettings{}, settingsError(CodeChatIDRequired, ErrChatIDRequired)
		}
	}
	return out, nil
}

func boolOr(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}
