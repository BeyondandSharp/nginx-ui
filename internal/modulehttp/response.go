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

type Envelope struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Body        string `json:"body"`
	Base64      bool   `json:"base64,omitempty"`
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
		c.Data(status, envelope.ContentType, body)
		return
	}
	if json.Valid(raw) {
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
		return
	}
	c.Data(http.StatusOK, "application/octet-stream", raw)
}
