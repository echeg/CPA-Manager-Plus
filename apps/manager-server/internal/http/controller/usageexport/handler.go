// Package usageexport serves the settings, status and manual run of the usage
// export to the external billing receiver under /usage-service/usage-export.
package usageexport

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
	usageexportsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/usageexport"
)

const (
	routePrefix = "/usage-service/usage-export"
	// settingsBodyLimit bounds a settings save; the body is a handful of
	// short fields.
	settingsBodyLimit = 16 << 10
	// runBodyLimit bounds a manual run request, which carries one hour.
	runBodyLimit = 1 << 10
)

// Error codes of rejected requests that are not settings validation errors
// (those carry the service's SettingsError code).
const (
	codeInvalidRequest  = "invalid_request"
	codeSettingsChanged = "settings_changed"
	codeRunInProgress   = "run_in_progress"
	codeNotConfigured   = "not_configured"
	codeStopping        = "stopping"
	codeFromMalformed   = "from_malformed"
	codeFromInFuture    = "from_in_future"
	codeFromTooOld      = "from_too_old"
)

// Handler serves the usage export endpoints. Every path needs the panel
// login, and no answer is cached.
type Handler struct{ App *app.Context }

// state is the answer of every successful request: the public settings, which
// never carry the service key, and the run status.
type state struct {
	Settings usageexportsvc.SettingsView `json:"settings"`
	Status   usageexportsvc.Status       `json:"status"`
}

type runInput struct {
	From string `json:"from"`
}

func (h *Handler) Handle(w http.ResponseWriter, r *http.Request) {
	if !middleware.AuthorizePanel(w, r, h.App.AdminAuthService) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	svc := h.App.UsageExportService
	if svc == nil {
		http.Error(w, "usage export unavailable", http.StatusServiceUnavailable)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, routePrefix)
	switch {
	case suffix == "" && r.Method == http.MethodGet:
		h.respond(w, r, svc, http.StatusOK, false)
	case suffix == "" && r.Method == http.MethodPut:
		h.save(w, r, svc)
	case suffix == "/run" && r.Method == http.MethodPost:
		h.run(w, r, svc)
	default:
		response.MethodNotAllowed(w)
	}
}

func (h *Handler) save(w http.ResponseWriter, r *http.Request, svc *usageexportsvc.Service) {
	var input usageexportsvc.SettingsInput
	if err := decodeBody(http.MaxBytesReader(w, r.Body, settingsBodyLimit), &input, false); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid request body")
		return
	}
	if err := svc.SaveSettings(r.Context(), input); err != nil {
		var settingsErr *usageexportsvc.SettingsError
		if errors.As(err, &settingsErr) {
			writeError(w, http.StatusBadRequest, settingsErr.Code, settingsErr.Error())
			return
		}
		if errors.Is(err, usageexportsvc.ErrSettingsChanged) {
			writeError(w, http.StatusConflict, codeSettingsChanged, err.Error())
			return
		}
		// Storage failures carry no key: the service key is only ever in
		// the input, which is never part of an error text.
		log.Printf("[usage-export] saving the settings failed: %v", err)
		http.Error(w, "usage export settings unavailable", http.StatusServiceUnavailable)
		return
	}
	h.respond(w, r, svc, http.StatusOK, false)
}

func (h *Handler) run(w http.ResponseWriter, r *http.Request, svc *usageexportsvc.Service) {
	var input runInput
	// The body is optional: an empty one runs from the receiver's cursor.
	if err := decodeBody(http.MaxBytesReader(w, r.Body, runBodyLimit), &input, true); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid request body")
		return
	}
	if err := svc.Trigger(r.Context(), input.From); err != nil {
		status, code := triggerErrorStatus(err)
		if code == "" {
			log.Printf("[usage-export] starting a manual run failed: %v", err)
			http.Error(w, "usage export unavailable", http.StatusServiceUnavailable)
			return
		}
		writeError(w, status, code, err.Error())
		return
	}
	h.respond(w, r, svc, http.StatusAccepted, true)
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

// triggerErrorStatus maps a rejected manual run to its HTTP status and code.
// An empty code means an internal failure.
func triggerErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, usageexportsvc.ErrRunInProgress):
		return http.StatusConflict, codeRunInProgress
	case errors.Is(err, usageexportsvc.ErrNotConfigured):
		return http.StatusConflict, codeNotConfigured
	case errors.Is(err, usageexportsvc.ErrStopping):
		return http.StatusConflict, codeStopping
	case errors.Is(err, usageexportsvc.ErrFromMalformed):
		return http.StatusBadRequest, codeFromMalformed
	case errors.Is(err, usageexportsvc.ErrFromInFuture):
		return http.StatusBadRequest, codeFromInFuture
	case errors.Is(err, usageexportsvc.ErrFromTooOld):
		return http.StatusBadRequest, codeFromTooOld
	default:
		return http.StatusServiceUnavailable, ""
	}
}

// respond answers with the current settings and status. started marks the
// answer to an accepted manual run: the run was claimed before this read, so
// it is reported as running even when it already finished; the page polls
// the status until running is false.
func (h *Handler) respond(w http.ResponseWriter, r *http.Request, svc *usageexportsvc.Service, code int, started bool) {
	settings, err := svc.Settings(r.Context())
	if err != nil {
		log.Printf("[usage-export] reading the settings failed: %v", err)
		http.Error(w, "usage export settings unavailable", http.StatusServiceUnavailable)
		return
	}
	status, err := svc.Status(r.Context())
	if err != nil {
		log.Printf("[usage-export] reading the status failed: %v", err)
		http.Error(w, "usage export status unavailable", http.StatusServiceUnavailable)
		return
	}
	if started {
		status.Running = true
	}
	response.JSON(w, code, state{Settings: settings, Status: status})
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	response.JSON(w, status, map[string]string{"error": message, "code": code})
}
