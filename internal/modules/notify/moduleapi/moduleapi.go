// Package moduleapi implements the notify HTTP API for the notify controller
// artifact. It depends only on the storage contract and the standard library,
// so cmd/plugins/notify can link it without importing the core, GORM or Gin.
//
// The wire shapes and helper semantics mirror the storage providers in
// internal/modules/notify/store and the cosy responses the builtin handlers
// returned before the API moved into the artifact. Reads and writes go through
// the module storage gateway only: the core keeps ownership of the collections
// and of notification delivery.
package moduleapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collections granted to the notify artifact by its manifest.
const (
	NotificationCollection = storageapi.Collection("notify/notifications")
	ChannelCollection      = storageapi.Collection("notify/channels")
)

const (
	// DefaultPageSize matches the cosy default; the core's configured page
	// size is not exported to an artifact, and the UI sends page_size.
	DefaultPageSize = 20
	// JSONContentType keeps the content type the cosy handlers produced.
	JSONContentType = "application/json; charset=utf-8"
	// RedactedValue mirrors settings.RedactedSensitiveValue, which the core
	// uses for service-token redaction. It is duplicated here because the
	// artifact must not link the core settings package.
	RedactedValue = "__NGINX_UI_REDACTED__"
)

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// ReadOnlyToken reports a service token without write scope. Stored
	// channel configuration must be redacted for such a caller.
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

// Server answers notify HTTP actions over a storage gateway client.
type Server struct {
	store storageapi.Store
}

// New returns a server over store.
func New(store storageapi.Store) *Server {
	return &Server{store: store}
}

// NewFromEnv connects to the storage gateway the core exported.
func NewFromEnv() (*Server, error) {
	store, err := modulekit.StorageFromEnv()
	if err != nil {
		return nil, err
	}
	return New(store), nil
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
	case path == "/api/notifications":
		switch method {
		case http.MethodGet:
			return s.listNotifications(ctx, values)
		case http.MethodDelete:
			return s.deleteAllNotifications(ctx)
		}
	case strings.HasPrefix(path, "/api/notifications/"):
		id := strings.TrimPrefix(path, "/api/notifications/")
		if id == "" || strings.Contains(id, "/") {
			return notFoundResponse()
		}
		switch method {
		case http.MethodGet:
			return s.getNotification(ctx, id)
		case http.MethodDelete:
			return s.deleteNotification(ctx, id)
		}
	case path == "/api/external_notifies":
		switch method {
		case http.MethodGet:
			return s.listChannels(ctx, values, params.ReadOnlyToken)
		case http.MethodPost:
			return s.createChannel(ctx, params.Body)
		}
	case strings.HasPrefix(path, "/api/external_notifies/"):
		id := strings.TrimPrefix(path, "/api/external_notifies/")
		if id == "" || strings.Contains(id, "/") {
			return notFoundResponse()
		}
		switch method {
		case http.MethodGet:
			return s.getChannel(ctx, id, params.ReadOnlyToken)
		case http.MethodPost, http.MethodPut, http.MethodPatch:
			return s.updateChannel(ctx, id, params.Body)
		case http.MethodDelete:
			return s.deleteChannel(ctx, id)
		}
	}
	return notFoundResponse()
}

// ErrorResponse renders one error in the cosy shape with an explicit status.
func ErrorResponse(status int, message string) Response {
	return jsonResponse(status, map[string]any{
		"code":    status,
		"message": message,
	})
}

func notFoundResponse() Response {
	return jsonResponse(http.StatusNotFound, map[string]any{
		"code":    http.StatusNotFound,
		"message": "not found",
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

func noContentResponse() Response {
	return Response{Status: http.StatusNoContent, ContentType: JSONContentType}
}

// storageErrorResponse maps a storage contract error to the status and body
// shape the current cosy handlers produced: a not-found record reads as 404
// with the gorm wording cosy uses, every other failure keeps the message.
func storageErrorResponse(err error) Response {
	var storageErr *storageapi.Error
	if !errors.As(err, &storageErr) {
		return ErrorResponse(http.StatusInternalServerError, err.Error())
	}
	switch storageErr.Code {
	case storageapi.CodeNotFound:
		message := storageErr.Message
		if message == "" {
			message = "record not found"
		}
		return jsonResponse(http.StatusNotFound, map[string]any{
			"code":    http.StatusNotFound,
			"message": message,
		})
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

// pagination reads the page and page_size query parameters the cosy handlers
// accepted. The configured core page size is not visible to an artifact, so an
// absent page_size uses the cosy default.
func pagination(values url.Values) (page, pageSize int) {
	page = castInt(values.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize = DefaultPageSize
	if raw := values.Get("page_size"); raw != "" {
		if parsed := castInt(raw); parsed > 0 {
			pageSize = parsed
		}
	}
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	return page, pageSize
}

func castInt(raw string) int {
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return value
}

// castBool mirrors spf13/cast's bool parsing, which the builtin handlers used:
// an unparsable value is false.
func castBool(raw string) bool {
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false
	}
	return value
}

func totalPages(total int64, pageSize int) int64 {
	if pageSize == 0 {
		pageSize = 10
	}
	pages := total / int64(pageSize)
	if total%int64(pageSize) > 0 {
		pages++
	}
	return pages
}

// paginationPayload is the snake_case cosy pagination object.
type paginationPayload struct {
	Total       int64 `json:"total"`
	PerPage     int   `json:"per_page"`
	CurrentPage int   `json:"current_page"`
	TotalPages  int64 `json:"total_pages"`
}

// dataList is the cosy page-number response.
type dataList struct {
	Data       any               `json:"data"`
	Pagination paginationPayload `json:"pagination"`
}

// fetchPage walks the provider cursor pages the same way notifystore.List and
// notifystore.ListChannels do, so a page-number API keeps its response shape
// without the provider supporting offsets.
func fetchPage[T any](
	ctx context.Context,
	store storageapi.Store,
	base storageapi.Query,
	page, pageSize int,
	decode func(storageapi.Record) (T, error),
) ([]T, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	skip := (page - 1) * pageSize
	fetched := 0
	cursor := ""
	items := make([]T, 0, pageSize)
	for len(items) < pageSize {
		pageQuery := base
		pageQuery.Cursor = cursor
		pageQuery.Limit = pageSize
		result, err := store.List(ctx, pageQuery)
		if err != nil {
			return nil, err
		}
		if len(result.Records) == 0 {
			break
		}
		for _, record := range result.Records {
			if fetched >= skip && len(items) < pageSize {
				item, decodeErr := decode(record)
				if decodeErr != nil {
					return nil, decodeErr
				}
				items = append(items, item)
			}
			fetched++
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return items, nil
}

// redactConfig hides every configuration value while keeping the keys, like
// internalmcp.RedactValues does in the core.
func redactConfig(config map[string]string) map[string]string {
	if config == nil {
		return nil
	}
	redacted := make(map[string]string, len(config))
	for key := range config {
		redacted[key] = RedactedValue
	}
	return redacted
}
