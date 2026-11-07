package dbprovider_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storage/dbprovider"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newProvider(t *testing.T) (*dbprovider.Provider, *gorm.DB, func(module string) storageapi.Store) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "storage-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	provider, err := dbprovider.New(db, "demo/items")
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(provider))
	broker.Grant("consumer", "demo/items")
	return provider, db, func(module string) storageapi.Store {
		broker.Grant(module, "demo/items")
		client, err := broker.Client(module, nil)
		require.NoError(t, err)
		return client
	}
}

func TestDBProviderCRUDAndEncryption(t *testing.T) {
	_, db, clientFor := newProvider(t)
	client := clientFor("consumer")
	ctx := context.Background()

	created, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items",
		Data:       json.RawMessage(`{"name":"db"}`),
		Secrets:    json.RawMessage(`{"token":"secret-value"}`),
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), created.Version)
	require.Nil(t, created.Secrets, "put responses are redacted")

	got, err := client.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	require.Nil(t, got.Secrets)

	// The raw column is encrypted and does not contain the plaintext.
	var raw string
	require.NoError(t, db.Raw("SELECT secrets FROM storage_records WHERE record_id = ?", created.ID).Scan(&raw).Error)
	require.NotEmpty(t, raw)
	require.NotContains(t, raw, "secret-value")

}

func TestDBProviderUpdateEncryptsSecrets(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	provider, err := dbprovider.New(db, "demo/items")
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(provider))
	broker.Grant("consumer", "demo/items")
	broker.GrantSecrets("consumer")
	client, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	ctx := context.Background()
	created, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items", Secrets: json.RawMessage(`{"token":"old-secret"}`),
	})
	require.NoError(t, err)
	got, err := client.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	got.Secrets = json.RawMessage(`{"token":"new-secret"}`)
	_, err = client.Put(ctx, got)
	require.NoError(t, err)

	var raw string
	require.NoError(t, db.Raw("SELECT secrets FROM storage_records WHERE record_id = ?", created.ID).Scan(&raw).Error)
	require.NotContains(t, raw, "new-secret")
	got, err = client.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"token":"new-secret"}`, string(got.Secrets))
}

func TestDBProviderSecretsWithGrant(t *testing.T) {
	_, _, _ = newProvider(t)
	// Rebuild with a broker we keep so the secrets grant can be applied.
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	provider, err := dbprovider.New(db, "demo/items")
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(provider))
	broker.Grant("consumer", "demo/items")
	client, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	created, err := client.Put(context.Background(), storageapi.Record{
		Collection: "demo/items", Secrets: json.RawMessage(`{"token":"secret-value"}`),
	})
	require.NoError(t, err)

	broker.GrantSecrets("consumer")
	trusted, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	got, err := trusted.Get(context.Background(), "demo/items", created.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"token":"secret-value"}`, string(got.Secrets))
}

func TestDBProviderVersioningPaginationBatch(t *testing.T) {
	_, _, clientFor := newProvider(t)
	client := clientFor("consumer")
	ctx := context.Background()
	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		record, err := client.Put(ctx, storageapi.Record{
			Collection: "demo/items", Data: json.RawMessage(`{"n":1}`),
		})
		require.NoError(t, err)
		ids = append(ids, record.ID)
	}
	page, err := client.List(ctx, storageapi.Query{Collection: "demo/items", Limit: 2})
	require.NoError(t, err)
	require.Len(t, page.Records, 2)
	require.NotEmpty(t, page.Next)
	second, err := client.List(ctx, storageapi.Query{Collection: "demo/items", Limit: 2, Cursor: page.Next})
	require.NoError(t, err)
	require.Len(t, second.Records, 1)

	got, err := client.Get(ctx, "demo/items", ids[0])
	require.NoError(t, err)
	got.Data = json.RawMessage(`{"n":2}`)
	updated, err := client.Put(ctx, got)
	require.NoError(t, err)
	require.Equal(t, uint64(2), updated.Version)
	got.Version = 1
	_, err = client.Put(ctx, got)
	require.NotNil(t, err)

	// A failed batch leaves the first write untouched.
	err = client.Batch(ctx, "", []storageapi.Mutation{
		{Collection: "demo/items", Op: storageapi.OpPut, Record: &storageapi.Record{ID: "created", Data: json.RawMessage(`{}`)}},
		{Collection: "demo/items", Op: storageapi.OpDelete, ID: "missing"},
	})
	require.NotNil(t, err)
	_, getErr := client.Get(ctx, "demo/items", "created")
	require.NotNil(t, getErr)

	mutations := []storageapi.Mutation{{
		Collection: "demo/items", Op: storageapi.OpPut, Record: &storageapi.Record{ID: "once", Data: json.RawMessage(`{}`)},
	}}
	require.NoError(t, client.Batch(ctx, "key", mutations))
	require.NoError(t, client.Batch(ctx, "key", mutations))
}

func TestDBProviderPersistence(t *testing.T) {
	_, db, clientFor := newProvider(t)
	client := clientFor("consumer")
	created, err := client.Put(context.Background(), storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"name":"persisted"}`),
	})
	require.NoError(t, err)

	provider, err := dbprovider.New(db, "demo/items")
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(provider))
	broker.Grant("consumer", "demo/items")
	reopened, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	got, err := reopened.Get(context.Background(), "demo/items", created.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"persisted"}`, string(got.Data))
	require.True(t, strings.Contains(rawTable(t, db), "persisted"))
}

func rawTable(t *testing.T, db *gorm.DB) string {
	t.Helper()
	var rows []model.StorageRecord
	require.NoError(t, db.Find(&rows).Error)
	encoded, err := json.Marshal(rows)
	require.NoError(t, err)
	return string(encoded)
}

func TestDBProviderIdempotencyPersistsAcrossReopen(t *testing.T) {
	_, db, clientFor := newProvider(t)
	client := clientFor("consumer")
	ctx := context.Background()
	mutations := []storageapi.Mutation{{
		Collection: "demo/items", Op: storageapi.OpPut,
		Record: &storageapi.Record{ID: "once", Data: json.RawMessage(`{}`)},
	}}
	require.NoError(t, client.Batch(ctx, "persisted-key", mutations))

	provider, err := dbprovider.New(db, "demo/items")
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(provider))
	broker.Grant("consumer", "demo/items")
	reopened, err := broker.Client("consumer", nil)
	require.NoError(t, err)
	require.NoError(t, reopened.Batch(ctx, "persisted-key", mutations))
	page, err := reopened.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
}

func TestDBProviderCount(t *testing.T) {
	_, _, clientFor := newProvider(t)
	client := clientFor("consumer")
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_, err := client.Put(ctx, storageapi.Record{Collection: "demo/items", Data: json.RawMessage(`{}`)})
		require.NoError(t, err)
	}
	count, err := client.Count(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Equal(t, int64(3), count)
}
