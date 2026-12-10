package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	alertingsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/alerting"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

func TestAlertsTelegramDefaultsAgree(t *testing.T) {
	if config.DefaultAlertsTelegramBaseURL != alertingsvc.DefaultTelegramBaseURL {
		t.Fatalf("config default %q differs from the notifier default %q",
			config.DefaultAlertsTelegramBaseURL, alertingsvc.DefaultTelegramBaseURL)
	}
}

func TestFromExistingSendsAlertsToTheConfiguredTelegramOrigin(t *testing.T) {
	const token = "123456789:AAFakeTokenForContextTestsOnly_xyz"
	var (
		mu    sync.Mutex
		paths []string
	)
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	}))
	t.Cleanup(telegram.Close)

	cfg := testutil.NewConfig(t)
	cfg.AlertsTelegramBaseURL = telegram.URL
	st := testutil.NewStore(t, cfg)
	appCtx := FromExisting(cfg, st, nil, 0, nil, nil, nil, "test-service")
	if appCtx.AlertingService == nil {
		t.Fatal("AlertingService is nil")
	}

	ctx := context.Background()
	if _, err := appCtx.AlertingService.SaveSettings(ctx, alertingsvc.SettingsInput{BotToken: token, ChatID: "42"}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if err := appCtx.AlertingService.SendTest(ctx); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/bot"+token+"/sendMessage" {
		t.Fatalf("Telegram calls = %v, want one sendMessage on the configured origin", paths)
	}
}
