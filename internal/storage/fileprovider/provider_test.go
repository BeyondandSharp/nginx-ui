package fileprovider_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storage/fileprovider"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

func newBroker(t *testing.T, dir string, module string) (storageapi.Store, *storage.Broker) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	provider, err := fileprovider.New(dir, "demo/items")
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(provider))
	broker.Grant(module, "demo/items")
	client, err := broker.Client(module, nil)
	require.NoError(t, err)
	return client, broker
}

func TestFileProviderPersistenceAndEncryption(t *testing.T) {
	dir := t.TempDir()
	client, _ := newBroker(t, dir, "consumer")
	ctx := context.Background()
	created, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items",
		Data:       json.RawMessage(`{"name":"file"}`),
		Secrets:    json.RawMessage(`{"token":"secret-value"}`),
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), created.Version)

	got, err := client.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	require.Nil(t, got.Secrets)

	// The secret must not appear in plaintext on disk.
	var files []string
	require.NoError(t, filepath.Walk(dir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !info.IsDir() && strings.HasSuffix(path, ".json") {
			files = append(files, path)
		}
		return nil
	}))
	require.NotEmpty(t, files)
	content, err := os.ReadFile(files[0])
	require.NoError(t, err)
	require.NotContains(t, string(content), "secret-value")

	keyInfo, err := os.Stat(filepath.Join(dir, ".storage-key"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), keyInfo.Mode().Perm())

	// Reopening the provider keeps the data and the key.
	client2, broker2 := newBroker(t, dir, "consumer")
	broker2.GrantSecrets("consumer")
	trusted, err := broker2.Client("consumer", nil)
	require.NoError(t, err)
	got, err = trusted.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"token":"secret-value"}`, string(got.Secrets))
	_, _ = client2, client
}

func TestFileProviderVersioningAndPagination(t *testing.T) {
	dir := t.TempDir()
	client, _ := newBroker(t, dir, "consumer")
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

	require.NoError(t, client.Delete(ctx, "demo/items", ids[1], nil))
	_, err = client.Get(ctx, "demo/items", ids[1])
	require.NotNil(t, err)
}

func TestFileProviderBatchAtomicityAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	client, _ := newBroker(t, dir, "consumer")
	ctx := context.Background()
	err := client.Batch(ctx, "", []storageapi.Mutation{
		{Collection: "demo/items", Op: storageapi.OpPut, Record: &storageapi.Record{ID: "created", Data: json.RawMessage(`{}`)}},
		{Collection: "demo/items", Op: storageapi.OpDelete, ID: "missing"},
	})
	require.NotNil(t, err)
	_, getErr := client.Get(ctx, "demo/items", "created")
	require.NotNil(t, getErr, "a failed batch must not create the first record")

	mutations := []storageapi.Mutation{{
		Collection: "demo/items", Op: storageapi.OpPut,
		Record: &storageapi.Record{ID: "once", Data: json.RawMessage(`{}`)},
	}}
	require.NoError(t, client.Batch(ctx, "key", mutations))
	require.NoError(t, client.Batch(ctx, "key", mutations))
	page, err := client.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
}

func TestFileProviderRejectsUnsafeCollections(t *testing.T) {
	_, err := fileprovider.New(t.TempDir(), "../escape")
	require.Error(t, err)
	_, err = fileprovider.New(t.TempDir(), "a/b/c")
	require.Error(t, err)
	_, err = fileprovider.New("", "demo/items")
	require.Error(t, err)
}

func TestFileProviderIdempotencyPersistsAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	client, _ := newBroker(t, dir, "consumer")
	ctx := context.Background()
	mutations := []storageapi.Mutation{{
		Collection: "demo/items", Op: storageapi.OpPut,
		Record: &storageapi.Record{ID: "once", Data: json.RawMessage(`{}`)},
	}}
	require.NoError(t, client.Batch(ctx, "persisted-key", mutations))

	reopened, _ := newBroker(t, dir, "consumer")
	require.NoError(t, reopened.Batch(ctx, "persisted-key", mutations))
	page, err := reopened.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
}

func TestFileProviderCount(t *testing.T) {
	dir := t.TempDir()
	client, _ := newBroker(t, dir, "consumer")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, err := client.Put(ctx, storageapi.Record{Collection: "demo/items", Data: json.RawMessage(`{}`)})
		require.NoError(t, err)
	}
	count, err := client.Count(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
}
