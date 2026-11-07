package storagehost_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/event"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/internal/storagehost"
	"github.com/stretchr/testify/require"
)

func newManager(t *testing.T) (*storagehost.Manager, *storage.Broker) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	broker := storage.NewBroker()
	return storagehost.New(t.TempDir(), storagehost.WithBroker(broker)), broker
}

func clientFor(t *testing.T, manager *storagehost.Manager, manifest agentapi.ModuleManifest) storageapi.Store {
	t.Helper()
	env, err := manager.EnvFor(manifest)
	require.NoError(t, err)
	require.NotEmpty(t, env["NGINX_UI_STORAGE_ENDPOINT"])
	client, err := modulekit.Storage(env["NGINX_UI_STORAGE_ENDPOINT"], env["NGINX_UI_STORAGE_TOKEN"])
	require.NoError(t, err)
	return client
}

func TestEnvForArtifactConsumer(t *testing.T) {
	manager, broker := newManager(t)
	require.NoError(t, broker.Register(storage.NewMemoryProvider("demo/items")))
	client := clientFor(t, manager, agentapi.ModuleManifest{
		Name: "consumer", Permissions: []string{"database"},
		Capabilities: []string{"store:demo/items"},
	})
	created, err := client.Put(context.Background(), storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"n":1}`),
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), created.Version)
}

func TestEnsureProviderLifecycle(t *testing.T) {
	manager, _ := newManager(t)
	providerManifest := agentapi.ModuleManifest{
		Name: "demo-provider", Permissions: []string{"database"},
		Provides: []string{"store:demo/items"},
	}
	require.NoError(t, manager.EnsureProvider(providerManifest))
	consumer := agentapi.ModuleManifest{
		Name: "consumer", Permissions: []string{"database"},
		Capabilities: []string{"store:demo/items"},
	}
	client := clientFor(t, manager, consumer)
	ctx := context.Background()
	created, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"name":"file"}`),
	})
	require.NoError(t, err)

	// Re-ensuring is idempotent.
	require.NoError(t, manager.EnsureProvider(providerManifest))

	// Removing the provider makes the collection unavailable.
	manager.RemoveProvider("demo-provider")
	_, err = client.List(ctx, storageapi.Query{Collection: "demo/items"})
	var storageErr *storageapi.Error
	require.ErrorAs(t, err, &storageErr)
	require.Equal(t, storageapi.CodeNotFound, storageErr.Code)

	// Re-registering keeps the persisted data.
	require.NoError(t, manager.EnsureProvider(providerManifest))
	got, err := client.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"file"}`, string(got.Data))
}

func TestManifestFromStateKeepsStorageFields(t *testing.T) {
	manifest := storagehost.ManifestFromState(agentapi.ModuleState{
		Name: "demo", Permissions: []string{"database"}, Provides: []string{"store:demo/items"},
	})
	require.Equal(t, "demo", manifest.Name)
	require.Contains(t, manifest.Permissions, "database")
	require.Contains(t, manifest.Provides, "store:demo/items")
}

type recordingHub struct {
	mu    sync.Mutex
	names []string
	data  []any
}

func (h *recordingHub) BroadcastMessage(name string, data interface{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.names = append(h.names, name)
	h.data = append(h.data, data)
}

func TestManagerPublishesStorageChanges(t *testing.T) {
	manager, _ := newManager(t)
	hub := &recordingHub{}
	event.GetEventBus().SetWebSocketHub(hub)
	t.Cleanup(func() { event.GetEventBus().SetWebSocketHub(nil) })

	require.NoError(t, manager.EnsureProvider(agentapi.ModuleManifest{
		Name: "demo-provider", Permissions: []string{"database"},
		Provides: []string{"store:demo/items"},
	}))
	client := clientFor(t, manager, agentapi.ModuleManifest{
		Name: "consumer", Permissions: []string{"database"},
		Capabilities: []string{"store:demo/items"},
	})
	_, err := client.Put(context.Background(), storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{}`),
	})
	require.NoError(t, err)

	hub.mu.Lock()
	defer hub.mu.Unlock()
	require.Contains(t, hub.names, "demo/items.changed")
}
