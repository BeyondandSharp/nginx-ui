package modulekit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
)

// JSONContentType is the content type the core handlers produce.
const JSONContentType = "application/json; charset=utf-8"

// Params is the HTTP action payload the core dispatches to an artifact.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
	// ReadOnlyToken reports a service token without write scope.
	ReadOnlyToken bool `json:"read_only_token"`
	// VerifiedTwoFactor reports an already verified secure session, used by the
	// host-mode artifact for its stronger public-key gate.
	VerifiedTwoFactor bool `json:"verified_two_factor,omitempty"`
	// User is the authenticated caller id, accepted for protocol parity.
	User uint64 `json:"user,omitempty"`
}

// Response is one HTTP result. The artifact worker turns it into the typed
// response envelope the core understands.
type Response struct {
	Status      int
	ContentType string
	// Headers carries single-value headers.
	Headers map[string]string
	// HeaderValues carries headers that repeat, such as Set-Cookie.
	HeaderValues http.Header
	Body         []byte
	// SensitiveRequest and SensitiveResponse carry the audit redaction markers
	// a handler set in another process.
	SensitiveRequest  bool
	SensitiveResponse bool
}

// ErrorResponse renders one error in the shape the storage-gateway artifacts
// return: a cosy-style code next to the message.
func ErrorResponse(status int, message string) Response {
	return JSONResponse(status, map[string]any{
		"code":    status,
		"message": message,
	})
}

// JSONResponse renders one JSON answer.
func JSONResponse(status int, payload any) Response {
	body, err := json.Marshal(payload)
	if err != nil {
		return Response{
			Status:      http.StatusInternalServerError,
			ContentType: JSONContentType,
			Body:        []byte(`{"code":500,"message":"failed to encode response"}`),
		}
	}
	return Response{Status: status, ContentType: JSONContentType, Body: body}
}

// NotFoundResponse is the shared missing-route answer.
func NotFoundResponse() Response {
	return ErrorResponse(http.StatusNotFound, "not found")
}

// NoContentResponse answers without a body.
func NoContentResponse() Response {
	return Response{Status: http.StatusNoContent, ContentType: JSONContentType}
}

// ResponseFromRecorder copies one recorded Gin response into the artifact
// envelope. Content-Type and Content-Length are derived from the envelope.
func ResponseFromRecorder(recorder *httptest.ResponseRecorder) Response {
	contentType := recorder.Header().Get("Content-Type")
	if contentType == "" {
		contentType = JSONContentType
	}
	headers := make(map[string]string)
	headerValues := make(http.Header)
	for name, values := range recorder.Header() {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Type", "Content-Length":
			continue
		}
		headerValues[name] = append([]string(nil), values...)
		headers[name] = joinHeader(values)
	}
	status := recorder.Code
	if status == 0 {
		status = http.StatusOK
	}
	return Response{
		Status:       status,
		ContentType:  contentType,
		Headers:      headers,
		HeaderValues: headerValues,
		Body:         recorder.Body.Bytes(),
	}
}

func joinHeader(values []string) string {
	joined := ""
	for i, value := range values {
		if i > 0 {
			joined += ", "
		}
		joined += value
	}
	return joined
}
