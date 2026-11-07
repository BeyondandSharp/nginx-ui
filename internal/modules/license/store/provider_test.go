package licensestore_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/license"
	licensestore "github.com/0xJacky/Nginx-UI/internal/modules/license/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

func newStore(t *testing.T) *storage.Broker {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	broker := storage.NewBroker()
	require.NoError(t, licensestore.Enable(broker))
	return broker
}

func TestLicenseProviderInventory(t *testing.T) {
	broker := newStore(t)
	reference, err := license.GetLicenseInfo()
	require.NoError(t, err)

	info, err := licensestore.ComponentInfo(context.Background())
	require.NoError(t, err)
	require.Len(t, info.Backend, len(reference.Backend))
	require.Len(t, info.Frontend, len(reference.Frontend))

	backend, err := licensestore.Licenses(context.Background(), "backend")
	require.NoError(t, err)
	require.Len(t, backend, len(reference.Backend))

	stats, err := licensestore.Stats(context.Background())
	require.NoError(t, err)
	require.Equal(t, len(reference.Backend)+len(reference.Frontend), stats["total"])

	// The provider is read-only.
	broker.Grant("consumer", licensestore.Collection)
	client, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	_, err = client.Put(context.Background(), storageapi.Record{
		Collection: licensestore.Collection, Data: json.RawMessage(`{}`),
	})
	require.Error(t, err)
}

func TestLicenseProviderScopeFilter(t *testing.T) {
	broker := newStore(t)
	broker.Grant("consumer", licensestore.Collection)
	client, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	where, err := json.Marshal(map[string]any{"scope": "frontend"})
	require.NoError(t, err)
	count, err := client.Count(context.Background(), storageapi.Query{
		Collection: licensestore.Collection, Where: where,
	})
	require.NoError(t, err)
	frontend, err := license.GetFrontendLicenses()
	require.NoError(t, err)
	require.Equal(t, int64(len(frontend)), count)

	page, err := client.List(context.Background(), storageapi.Query{
		Collection: licensestore.Collection, Where: where, Limit: 2,
	})
	require.NoError(t, err)
	require.LessOrEqual(t, len(page.Records), 2)
}

func TestLicenseProviderDisable(t *testing.T) {
	_ = newStore(t)
	licensestore.Disable()
	_, err := licensestore.ComponentInfo(context.Background())
	require.ErrorIs(t, err, licensestore.ErrDisabled)
}
