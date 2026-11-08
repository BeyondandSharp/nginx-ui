// Package moduleapi implements the audit read API for the audit controller
// artifact. It depends only on the storage contract, modulekit and the standard
// library, so cmd/plugins/audit can link it without importing the core, GORM or
// Gin.
//
// Request recording, the JSONL audit file, rotation and retention stay in the
// core. This package reads the two read-only collections the core registers
// during bootstrap (audit/events and audit/module-actions) through the module
// storage gateway and reproduces the wire shapes the builtin handlers returned.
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

// Collections granted to the audit artifact by its manifest.
const (
	// EventsCollection is the core-owned collection of recorded requests.
	EventsCollection = storageapi.Collection("audit/events")
	// ModuleActionsCollection is the core-owned collection of sensitive
	// module actions.
	ModuleActionsCollection = storageapi.Collection("audit/module-actions")
)

const (
	// DefaultLimit mirrors the builtin handlers: a missing, non-positive or
	// out-of-range limit falls back to 100.
	DefaultLimit = 100
	// MaxLimit is the largest limit the builtin handlers accepted.
	MaxLimit = 1000
	// MaxExportEntries bounds one export, matching the core audit store.
	MaxExportEntries = 10000
	// JSONContentType keeps the content type the builtin JSON handlers
	// produced.
	JSONContentType = "application/json; charset=utf-8"
)

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// ReadOnlyToken reports a service token without write scope. The audit
	// read API never returns secrets, so it needs no redaction, but the
	// dispatcher always sends it.
	ReadOnlyToken bool `json:"read_only_token"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
}

// Response is one HTTP result. The artifact worker turns it into the typed
// response envelope the core understands.
type Response struct {
	Status      int
	ContentType string
	Headers     map[string]string
	Body        []byte
}

// Server answers audit read actions over a storage gateway client.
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

	if method != http.MethodGet {
		return notFoundResponse()
	}
	switch path {
	case "/api/audit/events":
		return s.listEvents(ctx, values)
	case "/api/audit/events/export":
		return s.exportEvents(ctx, values)
	case "/api/audit/module-actions":
		return s.listModuleActions(ctx, values)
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

// storageErrorResponse maps a storage contract error to the status and body
// shape the current audit handlers produced. The read API never writes, so the
// only expected failures are a missing provider (unavailable) and an unknown
// collection.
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
	case storageapi.CodeDenied:
		return ErrorResponse(http.StatusForbidden, storageErr.Message)
	default:
		return ErrorResponse(http.StatusInternalServerError, storageErr.Error())
	}
}

// limitFromQuery returns the requested limit with the builtin rule: a value
// that is missing, non-positive, unparsable or above 1000 becomes 100.
func limitFromQuery(values url.Values) int {
	limit, err := strconv.Atoi(values.Get("limit"))
	if err != nil || limit <= 0 || limit > MaxLimit {
		return DefaultLimit
	}
	return limit
}

// fetchEntries walks the provider cursor pages and decodes at most limit
// records. The provider caps one page at storageapi.MaxLimit, so an export of
// 10000 entries takes several round trips.
func fetchEntries[T any](ctx context.Context, store storageapi.Store, query storageapi.Query, limit int) ([]T, error) {
	items := make([]T, 0, limit)
	cursor := ""
	for len(items) < limit {
		pageQuery := query
		pageQuery.Cursor = cursor
		remaining := limit - len(items)
		if remaining > storageapi.MaxLimit {
			remaining = storageapi.MaxLimit
		}
		pageQuery.Limit = remaining
		page, err := store.List(ctx, pageQuery)
		if err != nil {
			return nil, err
		}
		for _, record := range page.Records {
			var item T
			if err := json.Unmarshal(record.Data, &item); err != nil {
				return nil, err
			}
			items = append(items, item)
			if len(items) == limit {
				break
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	return items, nil
}
