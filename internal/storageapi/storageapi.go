// Package storageapi is the versioned storage contract shared by the core,
// builtin modules and artifact modules. It imports the standard library only,
// so a module artifact can link it without pulling in the core.
package storageapi

import (
	"context"
	"encoding/json"
)

// Version identifies the storage contract. It is versioned separately from the
// module manifest api_version.
const Version = "store.v1"

// EventSchema identifies the committed-write event payload contract.
const EventSchema = "store.v1"

const (
	// DefaultLimit is the page size a provider uses when the query omits one.
	DefaultLimit = 100
	// MaxLimit is the largest page a provider may return.
	MaxLimit = 500
)

// Error codes returned by a provider or the broker.
const (
	CodeNotFound    = "not_found"
	CodeConflict    = "conflict"
	CodeDenied      = "denied"
	CodeUnsupported = "unsupported"
	CodeUnavailable = "unavailable"
)

// Operation names accepted by Provider.Serve and the Store methods.
const (
	OpGet    = "get"
	OpList   = "list"
	OpPut    = "put"
	OpDelete = "delete"
	OpBatch  = "batch"
	OpCount  = "count"
)

// Collection names one set of records owned by a provider, in the form
// "<owner>/<name>", for example "cert-store/certificates".
type Collection string

// Record is one stored document. Data holds the provider's fields; Secrets
// holds fields the provider encrypted at rest and redacted unless the caller is
// allowed to read them.
type Record struct {
	ID         string          `json:"id"`
	Collection Collection      `json:"collection,omitempty"`
	Version    uint64          `json:"version"`
	Data       json.RawMessage `json:"data,omitempty"`
	Secrets    json.RawMessage `json:"secrets,omitempty"`
}

// Sort orders a list query.
type Sort struct {
	Field string `json:"field"`
	Desc  bool   `json:"desc,omitempty"`
}

// Query selects records. Where is a provider-defined filter, never SQL.
type Query struct {
	Collection  Collection      `json:"collection"`
	Where       json.RawMessage `json:"where,omitempty"`
	Sort        []Sort          `json:"sort,omitempty"`
	Cursor      string          `json:"cursor,omitempty"`
	Limit       int             `json:"limit,omitempty"`
	WithSecrets bool            `json:"with_secrets,omitempty"`
}

// Page is one page of list results. Next is an opaque cursor with a stable
// order.
type Page struct {
	Records []Record `json:"records"`
	Next    string   `json:"next,omitempty"`
}

// Mutation is one write inside a batch.
type Mutation struct {
	Collection Collection `json:"collection"`
	Op         string     `json:"op"` // put, delete
	Record     *Record    `json:"record,omitempty"`
	ID         string     `json:"id,omitempty"`
	IfVersion  *uint64    `json:"if_version,omitempty"`
}

// Request is one operation on the wire. Get uses ID; list uses Query; writes use
// Mutations (a single put or delete is a one-mutation batch).
type Request struct {
	Op          string     `json:"op"` // get, list, put, delete, batch
	ID          string     `json:"id,omitempty"`
	Query       *Query     `json:"query,omitempty"`
	Mutations   []Mutation `json:"mutations,omitempty"`
	Idempotency string     `json:"idempotency_key,omitempty"`
}

// Response is the provider's answer. A semantic failure is Error, not a
// transport error.
type Response struct {
	Record  *Record  `json:"record,omitempty"`
	Records []Record `json:"records,omitempty"`
	Next    string   `json:"next,omitempty"`
	Count   int64    `json:"count,omitempty"`
	Error   *Error   `json:"error,omitempty"`
}

// Error is a semantic storage failure. It implements error so a consumer can
// return it directly.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

// Caller is the identity the broker verified before it dispatched a request.
type Caller struct {
	Module  string // manifest name of the consumer
	NodeID  uint64 // selected node; zero means this core
	Secrets bool   // the consumer declared the secrets permission
}

// Store is the consumer-facing boundary. The core implements it in-process for
// a local provider; modulekit.Storage implements it over the gateway for an
// artifact.
type Store interface {
	Get(ctx context.Context, collection Collection, id string) (Record, error)
	List(ctx context.Context, query Query) (Page, error)
	// Count reports the number of records matching a query. Providers that do
	// not support it answer unsupported.
	Count(ctx context.Context, query Query) (int64, error)
	// Put creates when Record.Version is zero; otherwise it uses that version
	// as the optimistic guard and returns conflict on a stale one.
	Put(ctx context.Context, record Record) (Record, error)
	Delete(ctx context.Context, collection Collection, id string, ifVersion *uint64) error
	Batch(ctx context.Context, idempotencyKey string, mutations []Mutation) error
}

// Provider is implemented by the core service or the module that owns one or
// more collections. It runs their migrations and answers every request.
type Provider interface {
	// Collections reports the collections this provider owns.
	Collections() []Collection
	// Operations reports supported operations (get, list, put, delete, batch).
	Operations() []string
	// Serve handles one request. It must be safe for concurrent use. A returned
	// error is a transport failure; a semantic failure is Response.Error.
	Serve(ctx context.Context, caller Caller, req Request) (Response, error)
}

// Broker routes a request to the provider that owns the collection. It is the
// only component that knows whether a provider is local, remote or file-backed.
type Broker interface {
	Register(provider Provider) error
	Client(module string, granted []Collection) (Store, error)
	Serve(ctx context.Context, caller Caller, req Request) (Response, error)
}

// NormalizeLimit applies the contract's default and maximum page size.
func NormalizeLimit(limit int) int {
	if limit <= 0 {
		return DefaultLimit
	}
	if limit > MaxLimit {
		return MaxLimit
	}
	return limit
}
