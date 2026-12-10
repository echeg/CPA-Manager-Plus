package setting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
)

const alertSettingsKey = "alerts_settings_v1"
const alertStateKey = "alerts_state_v1"

// SaveAlertSettings persists the alert settings with the bot token protected
// the same way as the CPA management key. Without a new token, a stored token
// that could not be decrypted is written back as it was stored.
func (r *repository) SaveAlertSettings(ctx context.Context, settings model.AlertSettings) error {
	settings.UpdatedAtMS = time.Now().UnixMilli()
	switch {
	case settings.BotToken == "" && settings.UnreadableBotToken != "":
		settings.BotToken = settings.UnreadableBotToken
	case r.protector != nil:
		value, err := r.protector.ProtectString(settings.BotToken)
		if err != nil {
			return err
		}
		settings.BotToken = value
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return upsertSetting(ctx, r.db, alertSettingsKey, data, settings.UpdatedAtMS)
}

// LoadAlertSettings reads the alert settings. A stored bot token that cannot
// be decrypted does not fail the load: the settings come back with an empty
// token and BotTokenUnreadable set, so the panel can ask for a new token
// instead of the whole feature becoming unreadable.
func (r *repository) LoadAlertSettings(ctx context.Context) (model.AlertSettings, bool, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, `select value from settings where key = ?`, alertSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return model.AlertSettings{}, false, nil
	}
	if err != nil {
		return model.AlertSettings{}, false, err
	}
	var settings model.AlertSettings
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return model.AlertSettings{}, false, err
	}
	if r.protector != nil {
		value, err := r.protector.UnprotectString(settings.BotToken)
		if err != nil {
			r.logUnreadableBotToken(settings.BotToken, err)
			settings.UnreadableBotToken = settings.BotToken
			settings.BotToken = ""
			settings.BotTokenUnreadable = true
		} else {
			settings.BotToken = value
		}
	}
	return settings, true, nil
}

// SaveAlertState stores the alert engine state as raw JSON.
func (r *repository) SaveAlertState(ctx context.Context, data []byte) error {
	return upsertSetting(ctx, r.db, alertStateKey, data, time.Now().UnixMilli())
}

// LoadAlertState returns the stored engine state JSON, or nil when none has
// been saved yet. Parsing is left to the alerting service.
func (r *repository) LoadAlertState(ctx context.Context) ([]byte, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, `select value from settings where key = ?`, alertStateKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []byte(raw), nil
}

// logUnreadableBotToken logs an undecryptable bot token once per stored
// value: the alert loop and the panel read the settings often, and the token
// stays unreadable until a new one is saved. The error text is fixed by the
// protector and never carries the stored value; the value itself is not
// logged.
func (r *repository) logUnreadableBotToken(stored string, err error) {
	r.unreadableBotTokenMu.Lock()
	defer r.unreadableBotTokenMu.Unlock()
	if r.unreadableBotTokenLogged && r.unreadableBotToken == stored {
		return
	}
	r.unreadableBotTokenLogged = true
	r.unreadableBotToken = stored
	log.Printf("[alerts] the stored Telegram bot token cannot be decrypted and must be entered again: %v", err)
}
