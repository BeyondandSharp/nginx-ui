package audit

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	auditmodule "github.com/0xJacky/Nginx-UI/internal/modules/audit"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy/logger"
)

const (
	sensitiveRequestAuditKey  = "SensitiveRequestAudit"
	sensitiveResponseAuditKey = "SensitiveResponseAudit"
)

// MarkSensitiveRequest prevents one-time or legacy credentials in a request
// from being copied into audit storage.
func MarkSensitiveRequest(c *gin.Context) {
	c.Set(sensitiveRequestAuditKey, true)
}

// MarkSensitiveResponse prevents one-time credentials in a response from
// being copied into audit storage.
func MarkSensitiveResponse(c *gin.Context) {
	c.Set(sensitiveResponseAuditKey, true)
}

// IsSensitiveRequest reports whether a handler marked the request body as
// carrying credential material. A controller artifact runs the handler in its
// own process and returns the marker with the answer, so the core applies the
// same redaction the in-process audit middleware applied before.
func IsSensitiveRequest(c *gin.Context) bool {
	value, ok := c.Get(sensitiveRequestAuditKey)
	if !ok {
		return false
	}
	sensitive, valid := value.(bool)
	return valid && sensitive
}

// IsSensitiveResponse reports whether a handler marked the response body as
// carrying credential material.
func IsSensitiveResponse(c *gin.Context) bool {
	value, ok := c.Get(sensitiveResponseAuditKey)
	if !ok {
		return false
	}
	sensitive, valid := value.(bool)
	return valid && sensitive
}

func LoggingMiddleware() gin.HandlerFunc {
	if os.Getenv("NGINX_UI_TEST_DISABLE_AUDIT") == "1" {
		return func(c *gin.Context) { c.Next() }
	}
	return logger.AuditMiddleware(func(c *gin.Context, logMap map[string]string) {
		var userId uint64
		if token, ok := c.Get(internalmcp.ServiceTokenPrincipalKey); ok {
			if principal, valid := token.(*internalmcp.ServiceTokenPrincipal); valid {
				userId = principal.CreatorID
				logMap["service_token_id"] = principal.PublicID
				logMap["service_token_name"] = principal.Name
			}
		} else if user, ok := c.Get("user"); ok {
			if currentUser, valid := user.(*model.User); valid {
				userId = currentUser.ID
			}
		}
		logMap["user_id"] = cast.ToString(userId)
		sanitizeAuditLog(c, logMap)
		recordRequest(c, logMap)
	})
}

func sanitizeAuditLog(c *gin.Context, logMap map[string]string) {
	responseHeaders := c.Writer.Header().Clone()
	if responseHeaders.Get("Set-Cookie") != "" {
		responseHeaders.Set("Set-Cookie", "[REDACTED]")
	}
	headers := c.Request.Header.Clone()
	for _, name := range []string{"Authorization", "X-Node-Secret", "Cookie", "X-MFA-Pre-Auth-ID", "X-Secure-Session-ID", "X-Passkey-Pre-Auth-ID", "X-Passkey-Session-ID", "X-Current-Password"} {
		if headers.Get(name) != "" {
			headers.Set(name, "[REDACTED]")
		}
	}
	if encodedHeaders, err := json.Marshal(headers); err == nil {
		logMap["req_header"] = string(encodedHeaders)
	}

	requestURL := *c.Request.URL
	query := requestURL.Query()
	if strings.HasSuffix(requestURL.Path, "/oidc_callback") || strings.HasSuffix(requestURL.Path, "/casdoor_callback") {
		for _, name := range []string{"code", "state"} {
			if query.Has(name) {
				query.Set(name, "[REDACTED]")
			}
		}
	}
	for _, name := range []string{"X-Secure-Session-ID", "token", "mfa_pre_auth"} {
		if query.Has(name) {
			query.Set(name, "[REDACTED]")
		}
	}
	if query.Has("node_secret") {
		query.Set("node_secret", "[REDACTED]")
		requestURL.RawQuery = query.Encode()
		logMap["req_url"] = requestURL.String()
	}
	requestURL.RawQuery = query.Encode()
	logMap["req_url"] = requestURL.String()
	path := c.Request.URL.Path
	if strings.Contains(path, "/mfa/pre_auth/") || strings.Contains(path, "/otp_") || strings.Contains(path, "/recovery_codes") || strings.Contains(path, "/2fa_secure_session/") || strings.HasSuffix(path, "/login") || strings.HasSuffix(path, "/oidc_callback") || strings.HasSuffix(path, "/casdoor_callback") || strings.Contains(path, "passkey") {
		logMap["req_body"] = "[sensitive request redacted]"
		logMap["resp_body"] = "[sensitive response redacted]"
		logMap["session_logs"] = "[sensitive session logs redacted]"
		if responseHeaders.Get("Location") != "" {
			responseHeaders.Set("Location", "[REDACTED]")
		}
	}
	if encodedHeaders, err := json.Marshal(responseHeaders); err == nil {
		logMap["resp_header"] = string(encodedHeaders)
	}
	if sensitive, ok := c.Get(sensitiveRequestAuditKey); ok {
		if isSensitive, valid := sensitive.(bool); valid && isSensitive {
			logMap["req_body"] = "[sensitive request redacted]"
		}
	}

	if sensitive, ok := c.Get(sensitiveResponseAuditKey); ok {
		if isSensitive, valid := sensitive.(bool); valid && isSensitive {
			logMap["resp_body"] = "[sensitive response redacted]"
		}
	}
}

// recordRequest stores one mutating request in the audit module's local trail.
// Headers, bodies and query strings are never copied; the path alone is kept.
func recordRequest(c *gin.Context, logMap map[string]string) {
	switch c.Request.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return
	}
	auditmodule.Record(auditmodule.Entry{
		Time:      time.Now().UTC(),
		RequestID: logMap["request_id"],
		UserID:    logMap["user_id"],
		IP:        logMap["ip"],
		Method:    c.Request.Method,
		Path:      c.Request.URL.Path,
		Status:    logMap["resp_status_code"],
		Latency:   logMap["latency"],
	})
}
