package agentapi

import (
	"encoding/json"
	"net/http"
)

// Stable error codes exposed by the agent. The controller surfaces these to
// the UI so an unsupported operation is distinguishable from a network error.
const (
	CodeInvalidRequest    = "invalid_request"
	CodeUnauthorized      = "unauthorized"
	CodePathNotAllowed    = "path_not_allowed"
	CodeApplyInProgress   = "apply_in_progress"
	CodeNginxTestFailed   = "nginx_test_failed"
	CodeNginxReloadFailed = "nginx_reload_failed"
	CodeUnsupported       = "capability_unsupported"
	CodeNotFound          = "not_found"
	CodeTooLarge          = "too_large"
	CodeRateLimited       = "rate_limited"
	CodeConflict          = "conflict"
	CodeInternal          = "internal_error"
)

// ErrorResponse is the only error envelope the agent returns.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody describes one agent error.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// DataResponse wraps successful payloads so clients can decode one envelope.
type DataResponse struct {
	Data any `json:"data,omitempty"`
}

// WriteRaw writes payload without an envelope. The pairing endpoints use it
// because the controller's existing relationship code decodes the raw object.
func WriteRaw(w http.ResponseWriter, status int, payload any) {
	writeJSON(w, status, payload)
}

// WriteData writes a successful JSON response.
func WriteData(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, DataResponse{Data: data})
}

// WriteError writes a stable JSON error response.
func WriteError(w http.ResponseWriter, status int, code, message string, details any) {
	writeJSON(w, status, ErrorResponse{Error: ErrorBody{
		Code:    code,
		Message: message,
		Details: details,
	}})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
