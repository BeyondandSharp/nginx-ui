// Package modulehttp defines the optional response envelope a module HTTP
// action may return when it needs control over status, content type or binary
// bodies. Plain JSON keeps the legacy behavior.
package modulehttp

import (
	"encoding/json"
	"net/http"
)

// Envelope carries an optional set of response headers, for example a
// Content-Disposition on a module-generated export.
type Envelope struct {
	Status      int               `json:"status"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers,omitempty"`
	// HeaderValues carries every value of a header, for responses that set one
	// header more than once. Headers alone is a map[string]string, so using it
	// for Set-Cookie would join the cookies with commas and corrupt them.
	// HeaderValues is applied after Headers, and its values are appended to
	// the response exactly as the module answered them.
	HeaderValues http.Header `json:"header_values,omitempty"`
	Body         string      `json:"body"`
	Base64       bool        `json:"base64,omitempty"`
	// SensitiveRequest and SensitiveResponse report that a handler marked the
	// request or response body as carrying credential material. The handler
	// runs in the module process while the audit middleware records the
	// request in the core process, so the marker travels as envelope data.
	SensitiveRequest  bool `json:"sensitive_request,omitempty"`
	SensitiveResponse bool `json:"sensitive_response,omitempty"`
}

// Sensitivity returns the audit redaction markers of an envelope response.
// Plain JSON answers carry none.
func Sensitivity(raw []byte) (sensitiveRequest, sensitiveResponse bool) {
	var envelope Envelope
	if json.Unmarshal(raw, &envelope) != nil {
		return false, false
	}
	return envelope.SensitiveRequest, envelope.SensitiveResponse
}
