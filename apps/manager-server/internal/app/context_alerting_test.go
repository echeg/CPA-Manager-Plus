package app

import (
	"path/filepath"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	alertingsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/alerting"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func TestFromExistingBuildsAlertingService(t *testing.T) {
	if config.DefaultAlertsTelegramBaseURL != alertingsvc.DefaultTelegramBaseURL {
		t.Fatalf("config default %q differs from the notifier default %q",
			config.DefaultAlertsTelegramBaseURL, alertingsvc.DefaultTelegramBaseURL)
	}
	for _, tc := range []struct {
		name, baseURL, want string
	}{
		{name: "empty means the default", baseURL: "", want: config.DefaultAlertsTelegramBaseURL},
		{name: "configured stub", baseURL: "http://127.0.0.1:8081", want: "http://127.0.0.1:8081"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := config.Config{
				DataDir:               dir,
				DBPath:                filepath.Join(dir, "usage.sqlite"),
				AlertsTelegramBaseURL: tc.baseURL,
			}
			st, err := store.Open(cfg.DBPath)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })

			ctx := FromExisting(cfg, st, nil, 0, nil, nil, nil, "test-service")
			if ctx.AlertingService == nil {
				t.Fatal("AlertingService is nil")
			}
			if got := ctx.AlertingService.TelegramBaseURL(); got != tc.want {
				t.Fatalf("TelegramBaseURL() = %q, want %q", got, tc.want)
			}
		})
	}
}
