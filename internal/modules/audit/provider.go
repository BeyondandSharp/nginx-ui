// Package auditmodule owns the core audit trail: it records mutating requests,
// writes and rotates the JSONL file, prunes entries outside the retention
// window and exposes the trail to the audit controller artifact through a
// read-only storage provider. The HTTP read API itself lives in
// internal/modules/audit/moduleapi and cmd/plugins/audit.
package auditmodule

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collections the core exposes to the audit controller artifact. They are
// read-only: the audit trail itself is written by the core.
const (
	// EventsCollection holds the recorded mutating requests, newest first.
	EventsCollection = storageapi.Collection("audit/events")
	// ModuleActionsCollection holds the sensitive module actions recorded by
	// internal/moduleaudit, newest first.
	ModuleActionsCollection = storageapi.Collection("audit/module-actions")
)

var (
	bootstrapMu  sync.Mutex
	bootstrapped bool
)

// Bootstrap starts core-owned request recording and registers the read-only
// audit storage provider on the process broker. The kernel calls it during
// startup, before the router is built, so recording does not depend on the
// audit controller artifact being installed. It is idempotent.
func Bootstrap() error {
	bootstrapMu.Lock()
	defer bootstrapMu.Unlock()
	// Recording is core-owned: it stays on even when the artifact is removed.
	SetEnabled(true)
	if bootstrapped {
		return nil
	}
	if err := storage.RegisterProvider(NewProvider()); err != nil {
		return err
	}
	bootstrapped = true
	return nil
}

// Provider exposes the core-owned audit trail through the storage contract. It
// is read-only: get, list and count are supported, and every write operation is
// rejected.
type Provider struct{}

// NewProvider returns a read-only audit storage provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{EventsCollection, ModuleActionsCollection}
}

// Operations implements storageapi.Provider. The broker rejects put, delete and
// batch before they reach Serve; Serve rejects them as well, so a direct caller
// cannot mistake the trail for a writable store.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(_ context.Context, _ storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch collectionOf(req) {
	case EventsCollection:
		return serveEvents(req)
	case ModuleActionsCollection:
		return serveModuleActions(req)
	default:
		return failure(storageapi.CodeNotFound, "unknown audit collection"), nil
	}
}

// eventWhere is the provider-side filter of audit/events. It mirrors the filter
// the builtin audit handlers accepted: an exact user id, a case-insensitive
// method, a path substring and an RFC 3339 lower bound on time.
type eventWhere struct {
	Method string `json:"method,omitempty"`
	UserID string `json:"user_id,omitempty"`
	Path   string `json:"path,omitempty"`
	Since  string `json:"since,omitempty"`
}

func serveEvents(req storageapi.Request) (storageapi.Response, error) {
	filter, filterErr := parseEventWhere(req)
	if filterErr != nil {
		return storageapi.Response{Error: filterErr}, nil
	}
	entries := All(filter)
	records := make([]storageapi.Record, 0, len(entries))
	for index, entry := range entries {
		data, err := json.Marshal(entry)
		if err != nil {
			return failure(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.Itoa(index), Collection: EventsCollection, Version: 1, Data: data,
		})
	}
	return respond(records, req)
}

func serveModuleActions(req storageapi.Request) (storageapi.Response, error) {
	entries := moduleaudit.All()
	records := make([]storageapi.Record, 0, len(entries))
	for index, entry := range entries {
		data, err := json.Marshal(entry)
		if err != nil {
			return failure(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.Itoa(index), Collection: ModuleActionsCollection, Version: 1, Data: data,
		})
	}
	return respond(records, req)
}

// respond applies one read operation to the ordered record list. Record IDs are
// the position in the newest-first list; the trail is append-only, so a new
// entry shifts the IDs of older entries, which is harmless for a read-only
// snapshot.
func respond(records []storageapi.Record, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		offset, err := strconv.Atoi(strings.TrimSpace(req.ID))
		if err != nil || offset < 0 || offset >= len(records) {
			return failure(storageapi.CodeNotFound, "record not found"), nil
		}
		record := records[offset]
		return storageapi.Response{Record: &record}, nil
	case storageapi.OpList:
		return listPage(records, req.Query), nil
	case storageapi.OpCount:
		return storageapi.Response{Count: int64(len(records))}, nil
	default:
		// Defensive: the broker rejects unsupported operations first.
		return failure(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func listPage(records []storageapi.Record, query *storageapi.Query) storageapi.Response {
	offset := 0
	limit := storageapi.DefaultLimit
	if query != nil {
		limit = storageapi.NormalizeLimit(query.Limit)
		if query.Cursor != "" {
			decoded, err := base64.RawURLEncoding.DecodeString(query.Cursor)
			if err != nil {
				return failure(storageapi.CodeUnsupported, "invalid cursor")
			}
			parsed, err := strconv.Atoi(string(decoded))
			if err != nil || parsed < 0 {
				return failure(storageapi.CodeUnsupported, "invalid cursor")
			}
			offset = parsed
		}
	}
	if offset > len(records) {
		offset = len(records)
	}
	end := offset + limit
	if end > len(records) {
		end = len(records)
	}
	page := storageapi.Response{Records: records[offset:end]}
	if end < len(records) {
		page.Next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
	}
	return page
}

func parseEventWhere(req storageapi.Request) (Filter, *storageapi.Error) {
	filter := Filter{}
	if req.Query == nil || len(req.Query.Where) == 0 {
		return filter, nil
	}
	var where eventWhere
	if err := json.Unmarshal(req.Query.Where, &where); err != nil {
		return filter, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "invalid audit filter"}
	}
	filter.Method = where.Method
	filter.UserID = where.UserID
	filter.Path = where.Path
	if where.Since != "" {
		since, err := time.Parse(time.RFC3339, where.Since)
		if err != nil {
			return filter, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "since must be RFC 3339"}
		}
		filter.Since = since
	}
	return filter, nil
}

func collectionOf(req storageapi.Request) storageapi.Collection {
	if req.Query != nil && req.Query.Collection != "" {
		return req.Query.Collection
	}
	for _, mutation := range req.Mutations {
		if mutation.Collection != "" {
			return mutation.Collection
		}
	}
	return ""
}

func failure(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
