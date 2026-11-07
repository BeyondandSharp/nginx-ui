// Package storagehost owns the process-wide storage gateway, the default
// broker and the file providers of artifact modules. A full core and a headless
// agent both use it; only the data root differs.
package storagehost

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/event"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storage/fileprovider"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Option customizes a Manager.
type Option func(*Manager)

// WithBroker injects a broker instead of the process-wide default.
func WithBroker(broker *storage.Broker) Option {
	return func(manager *Manager) { manager.broker = broker }
}

// Manager starts the gateway lazily and keeps one file provider per provider
// module.
type Manager struct {
	dataRoot string
	broker   *storage.Broker

	once     sync.Once
	gateway  *storage.Gateway
	endpoint string
	startErr error

	mu        sync.Mutex
	providers map[string]*fileprovider.Provider
}

// New returns a manager rooted at the module data directory.
func New(dataRoot string, options ...Option) *Manager {
	manager := &Manager{dataRoot: dataRoot, providers: make(map[string]*fileprovider.Provider)}
	for _, option := range options {
		option(manager)
	}
	if manager.broker == nil {
		manager.broker = storage.DefaultBroker()
	}
	return manager
}

// Broker returns the broker after the manager has started.
func (m *Manager) Broker() *storage.Broker {
	_ = m.start()
	return m.broker
}

// publishStorageChange forwards a committed storage write to the event bus.
func publishStorageChange(collection storageapi.Collection, recordID string, operation string, version uint64) {
	event.Publish(event.Event{
		Type: event.Type(string(collection) + ".changed"),
		Data: map[string]any{
			"schema": storageapi.EventSchema, "collection": string(collection),
			"id": recordID, "operation": operation, "version": version,
		},
	})
}

func (m *Manager) start() error {
	m.once.Do(func() {
		m.broker.SetPublisher(publishStorageChange)
		key, err := storage.NewKey()
		if err != nil {
			m.startErr = err
			return
		}
		gateway := storage.NewGateway(m.broker, key)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			m.startErr = err
			return
		}
		mux := http.NewServeMux()
		mux.Handle(storage.GatewayPath, gateway)
		mux.Handle(storage.RefreshPath, http.HandlerFunc(gateway.ServeRefreshHTTP))
		server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = server.Serve(listener) }()
		m.gateway = gateway
		m.endpoint = fmt.Sprintf("http://%s%s", listener.Addr().String(), storage.GatewayPath)
	})
	return m.startErr
}

// EnvFor returns the storage environment for an artifact module, or nil when
// the module has no store grant.
func (m *Manager) EnvFor(manifest agentapi.ModuleManifest) (map[string]string, error) {
	collections := storage.GrantsFromManifest(manifest)
	if len(collections) == 0 {
		return nil, nil
	}
	if err := m.start(); err != nil {
		return nil, err
	}
	m.broker.Grant(manifest.Name, collections...)
	return m.gateway.Env(m.endpoint, storage.Scope{
		Module:      manifest.Name,
		Collections: collections,
		Secrets:     storage.GrantsSecrets(manifest),
		Kind:        "access",
		ExpiresAt:   time.Now().Add(storage.AccessTokenTTL).Unix(),
	})
}

// EnsureProvider registers a file provider for a module that owns store
// collections. It is idempotent.
func (m *Manager) EnsureProvider(manifest agentapi.ModuleManifest) error {
	collections := storage.ProvidedCollections(manifest)
	if len(collections) == 0 {
		return nil
	}
	if err := m.start(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.providers[manifest.Name]; exists {
		return nil
	}
	provider, err := fileprovider.New(filepath.Join(m.dataRoot, manifest.Name), collections...)
	if err != nil {
		return err
	}
	if err := m.broker.Register(provider); err != nil {
		return err
	}
	m.providers[manifest.Name] = provider
	return nil
}

// RemoveProvider unregisters the provider of a disabled or uninstalled module.
// The data remains in the module directory.
func (m *Manager) RemoveProvider(module string) {
	m.mu.Lock()
	provider := m.providers[module]
	delete(m.providers, module)
	m.mu.Unlock()
	if provider != nil {
		m.broker.Unregister(provider)
	}
}

// ManifestFromState builds the subset of a manifest provider registration
// needs from a module state.
func ManifestFromState(state agentapi.ModuleState) agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        state.Name,
		Permissions: state.Permissions,
		Provides:    state.Provides,
	}
}
