// Package storage implements the host side of the module storage contract: the
// broker that routes a request to the provider owning a collection and enforces
// the host's grants.
package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// ErrNoGrant reports a module that was never granted a collection.
var ErrNoGrant = errors.New("module has no storage grant")

// Publisher receives committed write notifications. The host wires it to the
// event bus; a provider never publishes an event before its write commits.
type Publisher func(collection storageapi.Collection, recordID string, operation string, version uint64)

// Broker implements storageapi.Broker. Providers register the collections they
// own; the host grants collections to module names.
type Broker struct {
	mu        sync.RWMutex
	providers map[storageapi.Collection]storageapi.Provider
	grants    map[string]map[storageapi.Collection]bool
	secrets   map[string]bool
	publisher Publisher
}

// NewBroker returns an empty broker.
func NewBroker() *Broker {
	return &Broker{
		providers: make(map[storageapi.Collection]storageapi.Provider),
		grants:    make(map[string]map[storageapi.Collection]bool),
		secrets:   make(map[string]bool),
	}
}

// Register adds a provider. Collections must look like "<owner>/<name>" and be
// unique across the node.
func (b *Broker) Register(provider storageapi.Provider) error {
	if provider == nil {
		return errors.New("provider is required")
	}
	collections := provider.Collections()
	if len(collections) == 0 {
		return errors.New("provider owns no collections")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, collection := range collections {
		name := string(collection)
		if !strings.Contains(name, "/") || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
			return fmt.Errorf("invalid collection %q", name)
		}
		if _, exists := b.providers[collection]; exists {
			return fmt.Errorf("collection %q is already registered", name)
		}
	}
	for _, collection := range collections {
		b.providers[collection] = provider
	}
	return nil
}

// Unregister removes every collection of a provider. It is used when a module
// is disabled or uninstalled.
func (b *Broker) Unregister(provider storageapi.Provider) {
	if provider == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, collection := range provider.Collections() {
		if b.providers[collection] == provider {
			delete(b.providers, collection)
		}
	}
}

// CollectionState is one registered collection and the operations its
// provider supports.
type CollectionState struct {
	Collection storageapi.Collection `json:"collection"`
	Operations []string              `json:"operations"`
}

// GrantState is one module's storage grant.
type GrantState struct {
	Module      string                  `json:"module"`
	Collections []storageapi.Collection `json:"collections"`
	Secrets     bool                    `json:"secrets"`
}

// Snapshot is the observable state of the storage broker.
type Snapshot struct {
	Collections   []CollectionState `json:"collections"`
	Grants        []GrantState      `json:"grants"`
	MissingGrants []string          `json:"missing_grants,omitempty"`
	Publisher     bool              `json:"publisher"`
}

// Snapshot returns the registered collections, grants and grants that point at
// no registered provider. It is used by the module host storage view.
func (b *Broker) Snapshot() Snapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	snapshot := Snapshot{
		Publisher:     b.publisher != nil,
		Collections:   make([]CollectionState, 0),
		Grants:        make([]GrantState, 0),
		MissingGrants: make([]string, 0),
	}
	for collection, provider := range b.providers {
		snapshot.Collections = append(snapshot.Collections, CollectionState{
			Collection: collection, Operations: provider.Operations(),
		})
	}
	sort.Slice(snapshot.Collections, func(i, j int) bool {
		return snapshot.Collections[i].Collection < snapshot.Collections[j].Collection
	})
	for module, collections := range b.grants {
		state := GrantState{Module: module, Secrets: b.secrets[module]}
		for collection := range collections {
			state.Collections = append(state.Collections, collection)
		}
		sort.Slice(state.Collections, func(i, j int) bool { return state.Collections[i] < state.Collections[j] })
		snapshot.Grants = append(snapshot.Grants, state)
	}
	sort.Slice(snapshot.Grants, func(i, j int) bool { return snapshot.Grants[i].Module < snapshot.Grants[j].Module })
	for module, collections := range b.grants {
		for collection := range collections {
			if _, ok := b.providers[collection]; !ok {
				snapshot.MissingGrants = append(snapshot.MissingGrants, module+":"+string(collection))
			}
		}
	}
	sort.Strings(snapshot.MissingGrants)
	return snapshot
}

// SetPublisher installs the committed-write publisher.
func (b *Broker) SetPublisher(publisher Publisher) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publisher = publisher
}

// Grant allows one module to use the collections. The host calls it with the
// grants it parsed from the manifest.
func (b *Broker) Grant(module string, collections ...storageapi.Collection) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.grants[module] == nil {
		b.grants[module] = make(map[storageapi.Collection]bool)
	}
	for _, collection := range collections {
		b.grants[module][collection] = true
	}
}

// GrantSecrets allows one module to read plaintext secrets.
func (b *Broker) GrantSecrets(module string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.secrets[module] = true
}

// Client returns a Store scoped to one consumer. The host passes the
// collections it parsed from the manifest; the broker records them as grants.
func (b *Broker) Client(module string, granted []storageapi.Collection) (storageapi.Store, error) {
	if module == "" {
		return nil, ErrNoGrant
	}
	b.mu.Lock()
	if b.grants[module] == nil {
		b.grants[module] = make(map[storageapi.Collection]bool)
	}
	for _, collection := range granted {
		b.grants[module][collection] = true
	}
	secrets := b.secrets[module]
	b.mu.Unlock()
	return &client{broker: b, caller: storageapi.Caller{Module: module, Secrets: secrets}}, nil
}

// Serve validates the caller's grant and routes the request to the owning
// provider.
func (b *Broker) Serve(ctx context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if caller.Module == "" {
		return storageapi.Response{}, ErrNoGrant
	}
	collections := requestCollections(req)
	if len(collections) == 0 {
		return storageapi.Response{Error: &storageapi.Error{
			Code: storageapi.CodeUnsupported, Message: "request has no collection",
		}}, nil
	}
	b.mu.RLock()
	granted := b.grants[caller.Module]
	provider := b.providers[collections[0]]
	supported := make(map[string]bool)
	if provider != nil {
		for _, operation := range provider.Operations() {
			supported[operation] = true
		}
	}
	b.mu.RUnlock()
	for _, collection := range collections {
		if !granted[collection] {
			return storageapi.Response{Error: &storageapi.Error{
				Code: storageapi.CodeDenied, Message: "collection " + string(collection) + " is not granted",
			}}, nil
		}
	}
	if provider == nil {
		return storageapi.Response{Error: &storageapi.Error{
			Code: storageapi.CodeNotFound, Message: "no provider for " + string(collections[0]),
		}}, nil
	}
	for _, collection := range collections {
		b.mu.RLock()
		owner := b.providers[collection]
		b.mu.RUnlock()
		if owner != provider {
			return storageapi.Response{Error: &storageapi.Error{
				Code: storageapi.CodeUnsupported, Message: "batch spans multiple providers",
			}}, nil
		}
	}
	if !supported[req.Op] {
		return storageapi.Response{Error: &storageapi.Error{
			Code: storageapi.CodeUnsupported, Message: "operation " + req.Op + " is not supported",
		}}, nil
	}
	resp, err := provider.Serve(ctx, caller, req)
	if err != nil {
		return storageapi.Response{}, err
	}
	auditRequest(caller, req)
	if resp.Error == nil {
		b.publishRequest(req, resp)
		b.auditSecretRead(caller, req, resp)
	}
	return resp, nil
}

func (b *Broker) publishRequest(req storageapi.Request, resp storageapi.Response) {
	b.mu.RLock()
	publisher := b.publisher
	b.mu.RUnlock()
	if publisher == nil {
		return
	}
	for _, mutation := range req.Mutations {
		recordID := mutation.ID
		if mutation.Record != nil {
			recordID = mutation.Record.ID
		}
		if recordID == "" && len(req.Mutations) == 1 && resp.Record != nil {
			recordID = resp.Record.ID
		}
		if recordID == "" {
			continue
		}
		var version uint64
		if len(req.Mutations) == 1 && resp.Record != nil {
			version = resp.Record.Version
		}
		publisher(mutation.Collection, recordID, mutation.Op, version)
	}
}

func (b *Broker) auditSecretRead(caller storageapi.Caller, req storageapi.Request, resp storageapi.Response) {
	if !caller.Secrets || (req.Op != storageapi.OpGet && req.Op != storageapi.OpList) {
		return
	}
	collection := storageapi.Collection("")
	if req.Query != nil {
		collection = req.Query.Collection
	}
	hasSecrets := resp.Record != nil && len(resp.Record.Secrets) > 0
	for _, record := range resp.Records {
		if len(record.Secrets) > 0 {
			hasSecrets = true
			break
		}
	}
	if !hasSecrets {
		return
	}
	moduleaudit.Record(caller.Module, "store.secrets "+string(collection))
}

func requestCollections(req storageapi.Request) []storageapi.Collection {
	if len(req.Mutations) > 0 {
		collections := make([]storageapi.Collection, 0, len(req.Mutations))
		for _, mutation := range req.Mutations {
			collections = append(collections, mutation.Collection)
		}
		return collections
	}
	if req.Query != nil && req.Query.Collection != "" {
		return []storageapi.Collection{req.Query.Collection}
	}
	return nil
}

func auditRequest(caller storageapi.Caller, req storageapi.Request) {
	if req.Op == storageapi.OpGet || req.Op == storageapi.OpList {
		return
	}
	collections := requestCollections(req)
	if len(collections) == 0 {
		return
	}
	moduleaudit.Record(caller.Module, "store."+req.Op+" "+string(collections[0]))
}

// client adapts the wire types to the consumer-facing Store.
type client struct {
	broker *Broker
	caller storageapi.Caller
}

func (c *client) serve(ctx context.Context, req storageapi.Request) (storageapi.Response, error) {
	resp, err := c.broker.Serve(ctx, c.caller, req)
	if err != nil {
		return storageapi.Response{}, err
	}
	if resp.Error != nil {
		return storageapi.Response{}, resp.Error
	}
	return resp, nil
}

func (c *client) Get(ctx context.Context, collection storageapi.Collection, id string) (storageapi.Record, error) {
	resp, err := c.serve(ctx, storageapi.Request{
		Op: storageapi.OpGet, ID: id,
		Query: &storageapi.Query{Collection: collection},
	})
	if err != nil {
		return storageapi.Record{}, err
	}
	if resp.Record == nil {
		return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeNotFound}
	}
	return *resp.Record, nil
}

func (c *client) Count(ctx context.Context, query storageapi.Query) (int64, error) {
	resp, err := c.serve(ctx, storageapi.Request{Op: storageapi.OpCount, Query: &query})
	if err != nil {
		return 0, err
	}
	return resp.Count, nil
}

func (c *client) List(ctx context.Context, query storageapi.Query) (storageapi.Page, error) {
	resp, err := c.serve(ctx, storageapi.Request{Op: storageapi.OpList, Query: &query})
	if err != nil {
		return storageapi.Page{}, err
	}
	return storageapi.Page{Records: resp.Records, Next: resp.Next}, nil
}

func (c *client) Put(ctx context.Context, record storageapi.Record) (storageapi.Record, error) {
	if record.Collection == "" {
		return storageapi.Record{}, &storageapi.Error{
			Code: storageapi.CodeUnsupported, Message: "record has no collection",
		}
	}
	// A non-zero version is the optimistic guard for an update; zero creates.
	var guard *uint64
	if record.Version > 0 {
		version := record.Version
		guard = &version
	}
	resp, err := c.serve(ctx, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: record.Collection, Op: storageapi.OpPut, Record: &record, IfVersion: guard,
		}},
	})
	if err != nil {
		return storageapi.Record{}, err
	}
	if resp.Record == nil {
		return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeUnavailable}
	}
	return *resp.Record, nil
}

func (c *client) Delete(ctx context.Context, collection storageapi.Collection, id string, ifVersion *uint64) error {
	_, err := c.serve(ctx, storageapi.Request{
		Op: storageapi.OpDelete,
		Mutations: []storageapi.Mutation{{
			Collection: collection, Op: storageapi.OpDelete, ID: id, IfVersion: ifVersion,
		}},
	})
	return err
}

func (c *client) Batch(ctx context.Context, idempotencyKey string, mutations []storageapi.Mutation) error {
	if len(mutations) == 0 {
		return &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "empty batch"}
	}
	_, err := c.serve(ctx, storageapi.Request{
		Op: storageapi.OpBatch, Mutations: mutations, Idempotency: idempotencyKey,
	})
	return err
}
