//go:build !agent

package modulehttp

import (
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"
)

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
