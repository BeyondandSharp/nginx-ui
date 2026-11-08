// Package moduleapi implements the AI HTTP and WebSocket API for the AI
// controller artifact. It depends only on the storage contract, the
// artifact-safe LLM client and the standard library, so cmd/plugins/ai can link
// it without importing the core, GORM or Gin.
//
// The wire shapes and helper semantics mirror the builtin handlers in
// internal/modules/ai and the cosy responses they returned. Reads and writes go
// through the module storage gateway only: the core keeps ownership of the
// ai/sessions and ai/config collections, of the MCP transport and of the
// authentication middleware.
package moduleapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/pathutil"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collections granted to the AI artifact by its manifest.
const (
	SessionsCollection = storageapi.Collection("ai/sessions")
	ConfigCollection   = storageapi.Collection("ai/config")
)

// ConfigRecordID is the single configuration record.
const ConfigRecordID = "openai"

// TerminalAssistantPath marks a session that belongs to the terminal
// assistant instead of an nginx configuration file.
const TerminalAssistantPath = "__terminal_assistant__"

const (
	// JSONContentType keeps the content type the cosy handlers produced.
	JSONContentType = "application/json; charset=utf-8"
	// SSEContentType is the content type of a streaming chat response.
	SSEContentType = "text/event-stream"
	// RedactedValue mirrors settings.RedactedSensitiveValue, which the core
	// uses for the redacted API token. It is duplicated here because the
	// artifact must not link the core settings package.
	RedactedValue = "__NGINX_UI_REDACTED__"
)

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// ReadOnlyToken reports a service token without write scope.
	ReadOnlyToken bool `json:"read_only_token"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
}

// Response is one HTTP result. The artifact worker turns it into the typed
// response envelope the core understands.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// StreamStart is the typed first line of a streaming action, matching
// agentapi.ModuleStreamStart on the host side.
type StreamStart struct {
	Stream      bool              `json:"stream,omitempty"`
	Status      int               `json:"status"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
}

// Server answers AI HTTP actions over a storage gateway client.
type Server struct {
	store storageapi.Store
	// userID is the authenticated caller of a WebSocket session. The core
	// exports it in the module environment; a worker action leaves it zero.
	userID uint64
}

// New returns a server over store.
func New(store storageapi.Store) *Server {
	return &Server{store: store}
}

// NewFromEnv connects to the storage gateway the core exported and reads the
// authenticated user of a WebSocket session.
func NewFromEnv() (*Server, error) {
	store, err := modulekit.StorageFromEnv()
	if err != nil {
		return nil, err
	}
	server := New(store)
	if raw := os.Getenv("NGINX_UI_PLUGIN_USER_ID"); raw != "" {
		if id, err := strconv.ParseUint(raw, 10, 64); err == nil {
			server.userID = id
		}
	}
	return server, nil
}

// SetUserID sets the authenticated user of a WebSocket session.
func (s *Server) SetUserID(id uint64) {
	s.userID = id
}

// UserID returns the authenticated user of a WebSocket session.
func (s *Server) UserID() uint64 {
	return s.userID
}

// Serve routes one HTTP action. Unknown paths answer 404 so a misrouted
// request never looks successful.
func (s *Server) Serve(ctx context.Context, params Params) Response {
	method := strings.ToUpper(params.Method)
	path := strings.TrimSuffix(params.Path, "/")
	values, err := url.ParseQuery(params.Query)
	if err != nil {
		values = url.Values{}
	}

	switch {
	case path == "/api/llm_sessions":
		switch method {
		case http.MethodGet:
			return s.listSessions(ctx, values)
		case http.MethodPost:
			return s.createSession(ctx, params.Body)
		}
	case strings.HasPrefix(path, "/api/llm_sessions/"):
		rest := strings.TrimPrefix(path, "/api/llm_sessions/")
		switch {
		case strings.HasSuffix(rest, "/duplicate") && method == http.MethodPost:
			id := strings.TrimSuffix(rest, "/duplicate")
			if validSessionID(id) {
				return s.duplicateSession(ctx, id)
			}
		case method == http.MethodGet && validSessionID(rest):
			return s.getSession(ctx, rest)
		case method == http.MethodPut && validSessionID(rest):
			return s.updateSession(ctx, rest, params.Body)
		case method == http.MethodDelete && validSessionID(rest):
			return s.deleteSession(ctx, rest)
		}
	case path == "/api/llm_messages":
		switch method {
		case http.MethodGet:
			return s.getSessionByPath(ctx, values)
		case http.MethodPost:
			return s.createOrUpdateSessionByPath(ctx, params.Body)
		}
	case path == "/api/code_completion/enabled":
		if method == http.MethodGet {
			return s.codeCompletionEnabled(ctx)
		}
	case path == "/api/llm/models":
		if method == http.MethodPost {
			return s.listModels(ctx, params.Body)
		}
	case path == "/api/llm/chat_models":
		switch method {
		case http.MethodGet:
			return s.chatModels(ctx)
		case http.MethodPut, http.MethodPost:
			return s.saveChatModels(ctx, params.Body)
		}
	case path == "/api/generate_title":
		if method == http.MethodPost {
			return s.generateTitle(ctx, params.Body)
		}
	}
	return notFoundResponse()
}

// validSessionID rejects a session id that carries another path segment.
func validSessionID(id string) bool {
	return id != "" && !strings.Contains(id, "/")
}

// ErrorResponse renders one error in the cosy shape with an explicit status.
func ErrorResponse(status int, message string) Response {
	return jsonResponse(status, map[string]any{
		"code":    status,
		"message": message,
	})
}

// messageResponse renders the plain {"message": ...} body the builtin
// handlers used for a forbidden path.
func messageResponse(status int, message string) Response {
	return jsonResponse(status, map[string]any{"message": message})
}

func notFoundResponse() Response {
	return jsonResponse(http.StatusNotFound, map[string]any{
		"code":    http.StatusNotFound,
		"message": "not found",
	})
}

func recordNotFoundResponse() Response {
	return jsonResponse(http.StatusNotFound, map[string]any{
		"code":    http.StatusNotFound,
		"message": "record not found",
	})
}

func jsonResponse(status int, payload any) Response {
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

// storageErrorResponse maps a storage contract error to the status and body
// shape the builtin handlers produced through cosy.ErrHandler.
func storageErrorResponse(err error) Response {
	var storageErr *storageapi.Error
	if !errors.As(err, &storageErr) {
		return ErrorResponse(http.StatusInternalServerError, err.Error())
	}
	switch storageErr.Code {
	case storageapi.CodeNotFound:
		return recordNotFoundResponse()
	case storageapi.CodeConflict:
		return ErrorResponse(http.StatusConflict, storageErr.Message)
	case storageapi.CodeDenied:
		return ErrorResponse(http.StatusForbidden, storageErr.Message)
	default:
		return ErrorResponse(http.StatusInternalServerError, storageErr.Error())
	}
}

// validationError mirrors cosy's 406 ValidateError for a missing or malformed
// request field.
func validationError(field, message string) Response {
	return jsonResponse(http.StatusNotAcceptable, map[string]any{
		"scope":   "validate",
		"code":    http.StatusNotAcceptable,
		"message": "Requested with wrong parameters",
		"errors":  map[string]string{field: message},
	})
}

// bindJSON decodes the JSON action body. A malformed body answers the same 406
// shape cosy produced for a payload error.
func bindJSON(body string, target any) *Response {
	if body == "" {
		response := validationError("body", "EOF")
		return &response
	}
	if err := json.Unmarshal([]byte(body), target); err != nil {
		response := validationError("body", err.Error())
		return &response
	}
	return nil
}

// nginxConfRoot returns the nginx configuration directory of this core. The
// module environment carries the paths; the fallback matches the controller.
func nginxConfRoot() string {
	if dir := strings.TrimSpace(os.Getenv("NGINX_CONFIG_DIR")); dir != "" {
		return dir
	}
	if conf := strings.TrimSpace(os.Getenv("NGINX_CONF_PATH")); conf != "" {
		return filepath.Dir(conf)
	}
	return "/etc/nginx"
}

// isUnderNginxConf reports whether path stays inside the nginx configuration
// directory, using the same containment helper as the controller.
func isUnderNginxConf(path string) bool {
	return pathutil.IsUnderDirectory(path, nginxConfRoot())
}

// decodePathParam decodes the base64url path form the frontend sends for a
// filesystem path, before any containment check.
func decodePathParam(value string) string {
	const prefix = "b64_"
	remainder, ok := strings.CutPrefix(value, prefix)
	if !ok || remainder == "" {
		return value
	}
	decoded, err := base64.RawURLEncoding.DecodeString(remainder)
	if err != nil {
		if padded, paddedErr := base64.URLEncoding.DecodeString(remainder); paddedErr == nil {
			decoded = padded
		} else {
			return value
		}
	}
	if !utf8.Valid(decoded) || strings.ContainsRune(string(decoded), 0) {
		return value
	}
	return string(decoded)
}

// pathIsRejected reports whether the builtin handler would answer 403 for the
// path. The terminal assistant path is exempt.
func pathIsRejected(path string) bool {
	return path != TerminalAssistantPath && !isUnderNginxConf(path)
}
