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

const usageExportSettingsKey = "usage_export_settings_v1"
const usageExportStateKey = "usage_export_state_v1"

// SaveUsageExportSettings persists the usage export settings with the service
// key protected the same way as the CPA management key. Without a new key, a
// stored key that could not be decrypted is written back as it was stored.
func (r *repository) SaveUsageExportSettings(ctx context.Context, settings model.UsageExportSettings) error {
	settings.UpdatedAtMS = time.Now().UnixMilli()
	switch {
	case settings.ServiceKey == "" && settings.UnreadableServiceKey != "":
		settings.ServiceKey = settings.UnreadableServiceKey
	case r.protector != nil:
		value, err := r.protector.ProtectString(settings.ServiceKey)
		if err != nil {
			return err
		}
		settings.ServiceKey = value
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return upsertSetting(ctx, r.db, usageExportSettingsKey, data, settings.UpdatedAtMS)
}

// LoadUsageExportSettings reads the usage export settings. A stored service
// key that cannot be decrypted does not fail the load: the settings come back
// with an empty key and ServiceKeyUnreadable set, so the panel can ask for a
// new key instead of the whole feature becoming unreadable.
func (r *repository) LoadUsageExportSettings(ctx context.Context) (model.UsageExportSettings, bool, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, `select value from settings where key = ?`, usageExportSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return model.UsageExportSettings{}, false, nil
	}
	if err != nil {
		return model.UsageExportSettings{}, false, err
	}
	var settings model.UsageExportSettings
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return model.UsageExportSettings{}, false, err
	}
	if r.protector != nil {
		value, err := r.protector.UnprotectString(settings.ServiceKey)
		if err != nil {
			r.logUnreadableUsageExportKey(settings.ServiceKey, err)
			settings.UnreadableServiceKey = settings.ServiceKey
			settings.ServiceKey = ""
			settings.ServiceKeyUnreadable = true
		} else {
			settings.ServiceKey = value
		}
	}
	return settings, true, nil
}

// SaveUsageExportState stores the exporter's run status as raw JSON.
func (r *repository) SaveUsageExportState(ctx context.Context, data []byte) error {
	return upsertSetting(ctx, r.db, usageExportStateKey, data, time.Now().UnixMilli())
}

// LoadUsageExportState returns the stored run status JSON, or nil when no run
// has been recorded yet. Parsing is left to the exporter.
func (r *repository) LoadUsageExportState(ctx context.Context) ([]byte, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, `select value from settings where key = ?`, usageExportStateKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []byte(raw), nil
}

// logUnreadableUsageExportKey logs an undecryptable service key once per
// stored value: the scheduler and the panel read the settings every few
// seconds, and the key stays unreadable until a new one is saved. The error
// text is fixed by the protector and never carries the stored value; the
// value itself is not logged.
func (r *repository) logUnreadableUsageExportKey(stored string, err error) {
	r.unreadableKeyMu.Lock()
	defer r.unreadableKeyMu.Unlock()
	if r.unreadableKeyLogged && r.unreadableKey == stored {
		return
	}
	r.unreadableKeyLogged = true
	r.unreadableKey = stored
	log.Printf("[usage-export] the stored service key cannot be decrypted and must be entered again: %v", err)
}
