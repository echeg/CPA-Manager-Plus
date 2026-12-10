package alerting

import (
	"context"
	"net/http"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/worker"
)

// The service joins the collector's usage event fanout in main.go.
var (
	_ collector.UsageEventHandler         = (*Service)(nil)
	_ collector.UsageRuntimeConfigHandler = (*Service)(nil)
)

func TestWiring_FanoutPassesRuntimeConfigAndEventsToService(t *testing.T) {
	h := newHarness(t)
	h.cpa.setCredentials(subscriptionCred(ProviderClaude, "claude-a"))
	h.tick() // loads the routing profiles the fallback detector matches against

	ctx := context.Background()
	fanout := worker.NewUsageEventFanout(h.svc)

	fanout.UpdateRuntimeConfig(ctx, collector.RuntimeConfig{})
	if got := len(h.svc.wake); got != 1 {
		t.Fatalf("queued wakes after UpdateRuntimeConfig = %d, want 1", got)
	}
	if !h.svc.pollRequested.Load() {
		t.Fatal("UpdateRuntimeConfig through the fanout did not request a poll")
	}
	<-h.svc.wake
	h.svc.pollRequested.Store(false)

	fanout.HandleUsageEvents(ctx, collector.RuntimeConfig{}, failureEvents("claude-a", serviceT0,
		http.StatusUnauthorized, http.StatusBadGateway, http.StatusUnauthorized))
	h.svc.detectorMu.Lock()
	failures := h.svc.down.State().Credentials["claude-a"].Failures
	h.svc.detectorMu.Unlock()
	if failures != 3 {
		t.Fatalf("down failures recorded through the fanout = %d, want 3", failures)
	}
	if got := len(h.svc.wake); got != 0 {
		t.Fatalf("failure events woke Run (%d wakes); only an opened fallback episode should", got)
	}

	fanout.HandleUsageEvents(ctx, collector.RuntimeConfig{}, fallbackEvents(h.clock.Now(), 2))
	if got := len(h.svc.wake); got != 1 {
		t.Fatalf("queued wakes after a fallback event = %d, want 1", got)
	}
	if h.svc.pollRequested.Load() {
		t.Fatal("an event wake requested a poll; only UpdateRuntimeConfig should")
	}
}

func TestWiring_NewUsesDefaultTelegramBaseURL(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct{ in, want string }{
		{"", DefaultTelegramBaseURL},
		{"  ", DefaultTelegramBaseURL},
		{"http://127.0.0.1:9999/", "http://127.0.0.1:9999"},
	} {
		if got := New(h.store, h.resolver, tc.in).TelegramBaseURL(); got != tc.want {
			t.Fatalf("New(%q).TelegramBaseURL() = %q, want %q", tc.in, got, tc.want)
		}
	}
}
