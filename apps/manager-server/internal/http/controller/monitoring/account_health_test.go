package monitoring

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	accounthealthsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/accounthealth"
	adminauthsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/adminauth"
)

func newAccountHealthHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	st := newHandlerTestStore(t)
	const adminKey = "cpamp_test_key"
	credential, err := security.NewAdminCredential(adminKey, "test")
	if err != nil {
		t.Fatalf("create admin credential: %v", err)
	}
	if err := st.SaveAdminCredential(context.Background(), credential); err != nil {
		t.Fatalf("save admin credential: %v", err)
	}
	// The account health query is pinned to a derived index built by startup maintenance.
	if err := st.RunDerivedStartupMaintenance(context.Background()); err != nil {
		t.Fatalf("derived startup maintenance: %v", err)
	}
	return &Handler{App: &app.Context{
		AdminAuthService:     adminauthsvc.New(config.Config{}, st),
		AccountHealthService: accounthealthsvc.New(st.AccountHealth, time.Now),
	}}, adminKey
}

func doAccountHealth(h *Handler, key, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.Handle(rec, req)
	return rec
}

func TestHandleAccountHealthOK(t *testing.T) {
	h, key := newAccountHealthHandler(t)
	for _, target := range []string{
		"/v0/management/monitoring/account-health?window=1h",
		"/v0/management/monitoring/account-health",
	} {
		rec := doAccountHealth(h, key, http.MethodGet, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d body = %s", target, rec.Code, rec.Body.String())
		}
		var body struct {
			WindowMS int64             `json:"window_ms"`
			Accounts []json.RawMessage `json:"accounts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Accounts == nil || body.WindowMS != 3600000 {
			t.Fatalf("body = %s", rec.Body.String())
		}
	}
}

func TestHandleAccountHealthRejectsOtherWindow(t *testing.T) {
	h, key := newAccountHealthHandler(t)
	rec := doAccountHealth(h, key, http.MethodGet, "/v0/management/monitoring/account-health?window=24h")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestHandleAccountHealthRejectsPost(t *testing.T) {
	h, key := newAccountHealthHandler(t)
	rec := doAccountHealth(h, key, http.MethodPost, "/v0/management/monitoring/account-health")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestHandleAccountHealthRequiresAuth(t *testing.T) {
	h, _ := newAccountHealthHandler(t)
	rec := doAccountHealth(h, "wrong", http.MethodGet, "/v0/management/monitoring/account-health")
	if rec.Code == http.StatusOK {
		t.Fatalf("unauthorized request succeeded")
	}
}
