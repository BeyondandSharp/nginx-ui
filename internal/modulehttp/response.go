// Package modulehttp defines the optional response envelope a module HTTP
// action may return when it needs control over status, content type or binary
// bodies. Plain JSON keeps the legacy behavior.
package modulehttp

import (
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"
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

// Write writes either a typed module response or the raw payload.
func Write(c *gin.Context, raw []byte) {
	var envelope Envelope
	if json.Unmarshal(raw, &envelope) == nil && envelope.Status != 0 && envelope.ContentType != "" {
		status := envelope.Status
		if status < 100 || status > 599 {
			status = http.StatusOK
		}
		body := []byte(envelope.Body)
		if envelope.Base64 {
			if decoded, err := base64.StdEncoding.DecodeString(envelope.Body); err == nil {
				body = decoded
			}
		}
		for name, value := range envelope.Headers {
			c.Header(name, value)
		}
		// Multi-value headers are written as a whole list so a response with
		// several Set-Cookie lines keeps one cookie per line. A redirect keeps
		// its Location header here for the same reason.
		for name, values := range envelope.HeaderValues {
			key := http.CanonicalHeaderKey(name)
			c.Writer.Header()[key] = append([]string(nil), values...)
		}
		c.Data(status, envelope.ContentType, body)
		return
	}
	if json.Valid(raw) {
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
		return
	}
	c.Data(http.StatusOK, "application/octet-stream", raw)
}
