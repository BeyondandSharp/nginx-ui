// Package aistore exposes the AI module's records through the storage
// contract. The core keeps the tables: the LLM sessions and the provider
// configuration live in the database and in the controller settings, while the
// AI artifact reads and writes them through a least-privilege store grant.
//
// The package is the core half of the AI externalization. It has no HTTP
// surface and no Gin dependency, so the providers can be bootstrapped before
// the module host exists and reused by tests with an injected broker.
package aistore

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Name is the manifest name of the AI module and the storage consumer.
const Name = "ai"

// Collections owned by the core and granted to the AI artifact.
const (
	SessionsCollection = storageapi.Collection("ai/sessions")
	ConfigCollection   = storageapi.Collection("ai/config")
)

// ConfigRecordID is the single record of the configuration collection.
const ConfigRecordID = "openai"

// TerminalAssistantPath marks a session that belongs to the terminal
// assistant instead of an nginx configuration file.
const TerminalAssistantPath = "__terminal_assistant__"

// ErrUnavailable reports that the AI storage was not initialized yet.
var ErrUnavailable = errors.New("ai storage is unavailable")

// ErrDisabled reports that the AI module was disabled and its provider
// unregistered; callers must not fall back to direct table access.
var ErrDisabled = errors.New("ai storage is disabled")

// Provider adapts model.LLMSession and the LLM configuration to the storage
// contract. It owns both collections so one registry entry covers the module.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over the LLM tables and the controller
// settings.
func NewProvider(db *gorm.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if err := db.AutoMigrate(&model.LLMSession{}, &model.LLMModel{}); err != nil {
		return nil, err
	}
	return &Provider{db: db}, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{SessionsCollection, ConfigCollection}
}

// Operations implements storageapi.Provider. Sessions support the full record
// lifecycle; the configuration is read and replaced as one record.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete}
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(ctx context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch requestCollection(req) {
	case SessionsCollection:
		return p.serveSessions(caller, req)
	case ConfigCollection:
		return p.serveConfig(caller, req)
	default:
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
}

// requestCollection returns the collection a request addresses.
func requestCollection(req storageapi.Request) storageapi.Collection {
	if len(req.Mutations) > 0 {
		return req.Mutations[0].Collection
	}
	if req.Query != nil {
		return req.Query.Collection
	}
	return ""
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}

func encodeJSON(value any) (json.RawMessage, error) {
	return json.Marshal(value)
}

var (
	stateMu      sync.Mutex
	provider     *Provider
	broker       *storage.Broker
	bootstrapped bool
	disabled     bool
)

// Initialize registers the AI provider on broker and grants the artifact its
// collections. It is idempotent for the same broker and exported for tests and
// an explicit host bootstrap.
func Initialize(db *gorm.DB, target *storage.Broker) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if err := enableLocked(db, target); err != nil {
		return err
	}
	bootstrapped = true
	disabled = false
	return nil
}

func enableLocked(db *gorm.DB, target *storage.Broker) error {
	if target == nil {
		return ErrUnavailable
	}
	if provider != nil && broker == target {
		return nil
	}
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	created, err := NewProvider(db)
	if err != nil {
		return err
	}
	if err := target.Register(created); err != nil {
		return err
	}
	target.Grant(Name, SessionsCollection, ConfigCollection)
	target.GrantSecrets(Name)
	provider = created
	broker = target
	return nil
}

// Bootstrap registers the provider on the process broker during core startup.
// It is idempotent and does nothing without a database.
func Bootstrap() error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if bootstrapped {
		return nil
	}
	db := model.UseDB()
	if db == nil {
		return ErrUnavailable
	}
	if err := enableLocked(db, storage.DefaultBroker()); err != nil {
		return err
	}
	bootstrapped = true
	disabled = false
	return nil
}

// Disable unregisters the provider for the module lifecycle. A disabled
// provider never serves data and callers must report the capability as
// unavailable instead of reading the tables directly.
func Disable() {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	provider = nil
	broker = nil
	bootstrapped = false
	disabled = true
}

// Enabled reports whether the provider is registered.
func Enabled() bool {
	stateMu.Lock()
	defer stateMu.Unlock()
	return provider != nil && !disabled
}

// Client returns a store client for the AI artifact identity. The core keeps
// it for tests and for the core-side readers that need the same view.
func Client() (storageapi.Store, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider == nil || broker == nil {
		if disabled {
			return nil, ErrDisabled
		}
		return nil, ErrUnavailable
	}
	return broker.Client(Name, nil)
}
