// Package alerts serves the alert settings, the test message and the alert
// status under /usage-service/alerts.
package alerts

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/response"
	alertingsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/alerting"
)

const (
	routePrefix = "/usage-service/alerts"
	// settingsBodyLimit bounds a settings save; the body is a handful of
	// short fields.
	settingsBodyLimit = 16 << 10
	// testBodyLimit bounds a test request, which carries no fields.
	testBodyLimit = 1 << 10
)

// Error codes of rejected requests that are not settings validation errors
// (those carry the service's SettingsError code).
const (
	codeInvalidRequest  = "invalid_request"
	codeSettingsChanged = "settings_changed"
	codeSendFailed      = "send_failed"
)

// Handler serves the alerts endpoints. Every path needs the panel login, and
// no answer is cached.
type Handler struct{ App *app.Context }

// testResult is the answer of a delivered test message.
type testResult struct {
	OK bool `json:"ok"`
}

func (h *Handler) Handle(w http.ResponseWriter, r *http.Request) {
	if !middleware.AuthorizePanel(w, r, h.App.AdminAuthService) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	svc := h.App.AlertingService
	if svc == nil {
		http.Error(w, "alerts unavailable", http.StatusServiceUnavailable)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, routePrefix)
	switch {
	case suffix == "/settings" && r.Method == http.MethodGet:
		h.settings(w, r, svc)
	case suffix == "/settings" && r.Method == http.MethodPut:
		h.save(w, r, svc)
	case suffix == "/test" && r.Method == http.MethodPost:
		h.test(w, r, svc)
	case suffix == "/status" && r.Method == http.MethodGet:
		response.JSON(w, http.StatusOK, svc.Status())
	default:
		response.MethodNotAllowed(w)
	}
}

func (h *Handler) settings(w http.ResponseWriter, r *http.Request, svc *alertingsvc.Service) {
	view, err := svc.Settings(r.Context())
	if err != nil {
		log.Printf("[alerts] reading the settings failed: %v", err)
		http.Error(w, "alert settings unavailable", http.StatusServiceUnavailable)
		return
	}
	response.JSON(w, http.StatusOK, view)
}

func (h *Handler) save(w http.ResponseWriter, r *http.Request, svc *alertingsvc.Service) {
	var input alertingsvc.SettingsInput
	if err := decodeBody(http.MaxBytesReader(w, r.Body, settingsBodyLimit), &input, false); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid request body")
		return
	}
	view, err := svc.SaveSettings(r.Context(), input)
	if err != nil {
		var settingsErr *alertingsvc.SettingsError
		if errors.As(err, &settingsErr) {
			writeError(w, http.StatusBadRequest, settingsErr.Code, settingsErr.Error())
			return
		}
		if errors.Is(err, alertingsvc.ErrSettingsChanged) {
			writeError(w, http.StatusConflict, codeSettingsChanged, err.Error())
			return
		}
		// Storage failures carry no token: the token is only ever in the
		// input, which is never part of an error text.
		log.Printf("[alerts] saving the settings failed: %v", err)
		http.Error(w, "alert settings unavailable", http.StatusServiceUnavailable)
		return
	}
	response.JSON(w, http.StatusOK, view)
}

// test sends the test message synchronously; the notifier bounds the wait
// with its own deadline, and a closed request cancels it.
func (h *Handler) test(w http.ResponseWriter, r *http.Request, svc *alertingsvc.Service) {
	// The body is optional and carries nothing; it is only checked to be
	// one JSON object when present.
	var input struct{}
	if err := decodeBody(http.MaxBytesReader(w, r.Body, testBodyLimit), &input, true); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid request body")
		return
	}
	err := svc.SendTest(r.Context())
	if err == nil {
		response.JSON(w, http.StatusOK, testResult{OK: true})
		return
	}
	var settingsErr *alertingsvc.SettingsError
	if errors.As(err, &settingsErr) {
		writeError(w, http.StatusBadRequest, settingsErr.Code, settingsErr.Error())
		return
	}
	var sendErr *alertingsvc.SendError
	if errors.As(err, &sendErr) {
		// Already redacted by the service: no token, no response body.
		writeError(w, http.StatusBadGateway, codeSendFailed, sendErr.Message)
		return
	}
	log.Printf("[alerts] sending the test message failed: %v", err)
	http.Error(w, "alert settings unavailable", http.StatusServiceUnavailable)
}

// errBodyNotObject rejects a body that is not one JSON object.
var errBodyNotObject = errors.New("the body must be one JSON object")

// decodeBody reads the whole body before anything acts on it: exactly one
// JSON object and nothing after it but whitespace, within the reader's size
// limit. A `null` or any other non-object is refused, so it can never stand
// for zero-valued settings. allowEmpty accepts an empty body and leaves v
// unchanged.
func decodeBody(body io.Reader, v any, allowEmpty bool) error {
	dec := json.NewDecoder(body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return errBodyNotObject
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errBodyNotObject
		}
		return err
	}
	return json.Unmarshal(raw, v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	response.JSON(w, status, map[string]string{"error": message, "code": code})
}
