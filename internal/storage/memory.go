package storage

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"sort"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// MemoryProvider is an in-memory storageapi.Provider used by tests and by the
// Phase 0 conformance suite. It implements the full contract: versions,
// pagination, secret redaction, batch atomicity and idempotency.
type MemoryProvider struct {
	mu          sync.Mutex
	collections []storageapi.Collection
	data        map[storageapi.Collection]map[string]storageapi.Record
	completed   map[string]bool
}

// NewMemoryProvider returns a provider that owns the given collections.
func NewMemoryProvider(collections ...storageapi.Collection) *MemoryProvider {
	data := make(map[storageapi.Collection]map[string]storageapi.Record, len(collections))
	for _, collection := range collections {
		data[collection] = make(map[string]storageapi.Record)
	}
	return &MemoryProvider{
		collections: collections,
		data:        data,
		completed:   make(map[string]bool),
	}
}

// Collections implements storageapi.Provider.
func (p *MemoryProvider) Collections() []storageapi.Collection {
	return append([]storageapi.Collection(nil), p.collections...)
}

// Operations implements storageapi.Provider.
func (p *MemoryProvider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete, storageapi.OpBatch}
}

// Serve implements storageapi.Provider.
func (p *MemoryProvider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(caller, req)
	case storageapi.OpList:
		return p.list(caller, req)
	case storageapi.OpCount:
		return p.count(req)
	case storageapi.OpPut:
		return p.single(caller, req)
	case storageapi.OpDelete:
		return p.single(caller, req)
	case storageapi.OpBatch:
		return p.batch(caller, req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *MemoryProvider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "get requires a collection"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	records, ok := p.data[req.Query.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	record, ok := records[req.ID]
	if !ok {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	return storageapi.Response{Record: redact(caller, &record)}, nil
}

func (p *MemoryProvider) count(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a query"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	records, ok := p.data[req.Query.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	return storageapi.Response{Count: int64(len(records))}, nil
}

func (p *MemoryProvider) list(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a query"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	records, ok := p.data[req.Query.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	start := 0
	if req.Query.Cursor != "" {
		last, err := base64.RawURLEncoding.DecodeString(req.Query.Cursor)
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor"), nil
		}
		start = sort.SearchStrings(ids, string(last)) + 1
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	end := start + limit
	if end > len(ids) {
		end = len(ids)
	}
	page := make([]storageapi.Record, 0, end-start)
	for _, id := range ids[start:end] {
		record := records[id]
		page = append(page, *redactSecrets(caller, req.Query.WithSecrets, &record))
	}
	next := ""
	if end < len(ids) && end > 0 {
		next = base64.RawURLEncoding.EncodeToString([]byte(ids[end-1]))
	}
	return storageapi.Response{Records: page, Next: next}, nil
}

func (p *MemoryProvider) single(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, req.Op+" requires exactly one mutation"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	mutation := req.Mutations[0]
	records, ok := p.data[mutation.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	written, err := applyMutation(records, mutation)
	if err != nil {
		return storageapi.Response{Error: err}, nil
	}
	if written == nil {
		return storageapi.Response{}, nil
	}
	return storageapi.Response{Record: redact(caller, written)}, nil
}

func (p *MemoryProvider) batch(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) == 0 {
		return fail(storageapi.CodeUnsupported, "empty batch"), nil
	}
	key := caller.Module + "/" + req.Idempotency
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.Idempotency != "" && p.completed[key] {
		return storageapi.Response{}, nil
	}
	// Copy every affected collection so a failure leaves all data untouched.
	staged := make(map[storageapi.Collection]map[string]storageapi.Record)
	for _, collection := range p.collections {
		original, ok := p.data[collection]
		if !ok {
			continue
		}
		copied := make(map[string]storageapi.Record, len(original))
		for id, record := range original {
			copied[id] = record
		}
		staged[collection] = copied
	}
	for _, mutation := range req.Mutations {
		records, ok := staged[mutation.Collection]
		if !ok {
			return fail(storageapi.CodeNotFound, "unknown collection"), nil
		}
		if _, err := applyMutation(records, mutation); err != nil {
			return storageapi.Response{Error: err}, nil
		}
	}
	for collection, records := range staged {
		p.data[collection] = records
	}
	if req.Idempotency != "" {
		p.completed[key] = true
	}
	return storageapi.Response{}, nil
}

// applyMutation writes one mutation into a record map and returns the stored
// record for a put. It does not touch caller-visible data.
func applyMutation(records map[string]storageapi.Record, mutation storageapi.Mutation) (*storageapi.Record, *storageapi.Error) {
	switch mutation.Op {
	case storageapi.OpPut:
		if mutation.Record == nil {
			return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "put requires a record"}
		}
		record := *mutation.Record
		if record.ID == "" {
			record.ID = newRecordID()
		}
		current, exists := records[record.ID]
		if mutation.IfVersion != nil {
			if !exists {
				return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
			}
			if current.Version != *mutation.IfVersion {
				return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale version"}
			}
			record.Version = current.Version + 1
		} else {
			if exists {
				return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "record already exists"}
			}
			record.Version = 1
		}
		record.Collection = mutation.Collection
		records[record.ID] = record
		return &record, nil
	case storageapi.OpDelete:
		if mutation.ID == "" {
			return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "delete requires an id"}
		}
		current, exists := records[mutation.ID]
		if !exists {
			return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
		}
		if mutation.IfVersion != nil && current.Version != *mutation.IfVersion {
			return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale version"}
		}
		delete(records, mutation.ID)
		return nil, nil
	default:
		return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "unsupported mutation " + mutation.Op}
	}
}

func redact(caller storageapi.Caller, record *storageapi.Record) *storageapi.Record {
	return redactSecrets(caller, true, record)
}

func redactSecrets(caller storageapi.Caller, withSecrets bool, record *storageapi.Record) *storageapi.Record {
	copied := *record
	if !caller.Secrets || !withSecrets {
		copied.Secrets = nil
	}
	return &copied
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}

func newRecordID() string {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return "record"
	}
	return hex.EncodeToString(buffer)
}
