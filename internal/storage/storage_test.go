package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

func testBroker(t *testing.T) *Broker {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	broker := NewBroker()
	require.NoError(t, broker.Register(NewMemoryProvider("demo/items")))
	broker.Grant("consumer", "demo/items")
	return broker
}

func testClient(t *testing.T, broker *Broker, module string) storageapi.Store {
	t.Helper()
	client, err := broker.Client(module, nil)
	require.NoError(t, err)
	return client
}

func asStorageError(t *testing.T, err error) *storageapi.Error {
	t.Helper()
	var storageErr *storageapi.Error
	require.ErrorAs(t, err, &storageErr)
	return storageErr
}

func TestStoreCRUDAndVersions(t *testing.T) {
	broker := testBroker(t)
	client := testClient(t, broker, "consumer")
	ctx := context.Background()

	record, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"name":"first"}`),
	})
	require.NoError(t, err)
	require.NotEmpty(t, record.ID)
	require.Equal(t, uint64(1), record.Version)

	got, err := client.Get(ctx, "demo/items", record.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"first"}`, string(got.Data))

	// A second create with the same id is a conflict.
	_, err = client.Put(ctx, storageapi.Record{
		Collection: "demo/items", ID: record.ID, Data: json.RawMessage(`{"name":"again"}`),
	})
	require.Equal(t, storageapi.CodeConflict, asStorageError(t, err).Code)

	// Update with the version returned by the get.
	got.Data = json.RawMessage(`{"name":"second"}`)
	updated, err := client.Put(ctx, got)
	require.NoError(t, err)
	require.Equal(t, uint64(2), updated.Version)

	// A stale update is rejected.
	got.Version = 1
	_, err = client.Put(ctx, got)
	require.Equal(t, storageapi.CodeConflict, asStorageError(t, err).Code)

	require.NoError(t, client.Delete(ctx, "demo/items", record.ID, nil))
	_, err = client.Get(ctx, "demo/items", record.ID)
	require.Equal(t, storageapi.CodeNotFound, asStorageError(t, err).Code)
}

func TestStoreDeniedAndUnknownCollection(t *testing.T) {
	broker := testBroker(t)
	ctx := context.Background()

	intruder := testClient(t, broker, "intruder")
	_, err := intruder.Get(ctx, "demo/items", "missing")
	require.Equal(t, storageapi.CodeDenied, asStorageError(t, err).Code)

	broker.Grant("consumer", "demo/unknown")
	consumer := testClient(t, broker, "consumer")
	_, err = consumer.List(ctx, storageapi.Query{Collection: "demo/unknown"})
	require.Equal(t, storageapi.CodeNotFound, asStorageError(t, err).Code)
}

func TestStorePagination(t *testing.T) {
	broker := testBroker(t)
	client := testClient(t, broker, "consumer")
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_, err := client.Put(ctx, storageapi.Record{
			Collection: "demo/items", Data: json.RawMessage(`{"n":1}`),
		})
		require.NoError(t, err)
	}

	seen := make(map[string]bool)
	cursor := ""
	for pageIndex := 0; pageIndex < 10; pageIndex++ {
		page, err := client.List(ctx, storageapi.Query{Collection: "demo/items", Limit: 2, Cursor: cursor})
		require.NoError(t, err)
		require.LessOrEqual(t, len(page.Records), 2)
		for _, record := range page.Records {
			seen[record.ID] = true
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	require.Len(t, seen, 5)
	require.Equal(t, storageapi.MaxLimit, storageapi.NormalizeLimit(1000))
	require.Equal(t, storageapi.DefaultLimit, storageapi.NormalizeLimit(0))
}

func TestStoreSecretsRedaction(t *testing.T) {
	broker := testBroker(t)
	ctx := context.Background()
	consumer := testClient(t, broker, "consumer")
	record, err := consumer.Put(ctx, storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"name":"x"}`), Secrets: json.RawMessage(`{"key":"secret"}`),
	})
	require.NoError(t, err)

	got, err := consumer.Get(ctx, "demo/items", record.ID)
	require.NoError(t, err)
	require.Nil(t, got.Secrets, "a consumer without the secrets permission must not see secrets")

	broker.GrantSecrets("consumer")
	trusted := testClient(t, broker, "consumer")
	got, err = trusted.Get(ctx, "demo/items", record.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"key":"secret"}`, string(got.Secrets))

	page, err := consumer.List(ctx, storageapi.Query{Collection: "demo/items", WithSecrets: true})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	require.Nil(t, page.Records[0].Secrets, "list without the grant must still redact")
}

func TestStoreBatchIsAtomic(t *testing.T) {
	broker := testBroker(t)
	client := testClient(t, broker, "consumer")
	ctx := context.Background()

	stale := uint64(9)
	err := client.Batch(ctx, "", []storageapi.Mutation{
		{Collection: "demo/items", Op: storageapi.OpPut, Record: &storageapi.Record{
			ID: "created", Data: json.RawMessage(`{"n":1}`),
		}},
		{Collection: "demo/items", Op: storageapi.OpPut, ID: "missing", IfVersion: &stale, Record: &storageapi.Record{
			ID: "missing", Data: json.RawMessage(`{"n":2}`),
		}},
	})
	require.Equal(t, storageapi.CodeNotFound, asStorageError(t, err).Code)

	// The first mutation must not survive a failed batch.
	_, err = client.Get(ctx, "demo/items", "created")
	require.Equal(t, storageapi.CodeNotFound, asStorageError(t, err).Code)
}

func TestStoreBatchIdempotency(t *testing.T) {
	broker := testBroker(t)
	client := testClient(t, broker, "consumer")
	ctx := context.Background()
	mutations := []storageapi.Mutation{{
		Collection: "demo/items", Op: storageapi.OpPut,
		Record: &storageapi.Record{ID: "once", Data: json.RawMessage(`{"n":1}`)},
	}}
	require.NoError(t, client.Batch(ctx, "key-1", mutations))
	require.NoError(t, client.Batch(ctx, "key-1", mutations))

	page, err := client.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
}

func TestStoreBatchAcrossProviders(t *testing.T) {
	broker := testBroker(t)
	require.NoError(t, broker.Register(NewMemoryProvider("other/items")))
	broker.Grant("consumer", "other/items")
	client := testClient(t, broker, "consumer")
	ctx := context.Background()

	err := client.Batch(ctx, "", []storageapi.Mutation{
		{Collection: "demo/items", Op: storageapi.OpPut, Record: &storageapi.Record{ID: "a", Data: json.RawMessage(`{}`)}},
		{Collection: "other/items", Op: storageapi.OpPut, Record: &storageapi.Record{ID: "b", Data: json.RawMessage(`{}`)}},
	})
	require.Equal(t, storageapi.CodeUnsupported, asStorageError(t, err).Code)
}

func TestStoreDeniesCallerWithoutModule(t *testing.T) {
	broker := testBroker(t)
	_, err := broker.Client("", nil)
	require.ErrorIs(t, err, ErrNoGrant)

	_, err = broker.Serve(context.Background(), storageapi.Caller{}, storageapi.Request{Op: storageapi.OpGet})
	require.ErrorIs(t, err, ErrNoGrant)
}

func TestStorageErrorImplementsError(t *testing.T) {
	err := &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale"}
	require.Equal(t, "conflict: stale", err.Error())
	var target *storageapi.Error
	require.True(t, errors.As(err, &target))
}

func TestBrokerPublishesCommittedWrites(t *testing.T) {
	broker := testBroker(t)
	client := testClient(t, broker, "consumer")
	ctx := context.Background()
	type published struct {
		collection string
		id         string
		operation  string
		version    uint64
	}
	var events []published
	broker.SetPublisher(func(collection storageapi.Collection, id string, operation string, version uint64) {
		events = append(events, published{string(collection), id, operation, version})
	})

	record, err := client.Put(ctx, storageapi.Record{Collection: "demo/items", Data: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, record.ID, events[0].id)
	require.Equal(t, storageapi.OpPut, events[0].operation)
	require.Equal(t, record.Version, events[0].version)

	// A failed get does not publish.
	_, _ = client.Get(ctx, "demo/items", "missing")
	require.Len(t, events, 1)

	require.NoError(t, client.Delete(ctx, "demo/items", record.ID, nil))
	require.Len(t, events, 2)
	require.Equal(t, storageapi.OpDelete, events[1].operation)
}

func TestBrokerAuditsSecretReads(t *testing.T) {
	broker := testBroker(t)
	broker.GrantSecrets("consumer")
	client := testClient(t, broker, "consumer")
	ctx := context.Background()
	record, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items", Secrets: json.RawMessage(`{"key":"x"}`),
	})
	require.NoError(t, err)
	_, err = client.Get(ctx, "demo/items", record.ID)
	require.NoError(t, err)

	found := false
	for _, entry := range moduleaudit.List(20) {
		if entry.Action == "store.secrets demo/items" {
			found = true
		}
	}
	require.True(t, found, "a secret read must be audited")
}

func TestStoreCount(t *testing.T) {
	broker := testBroker(t)
	client := testClient(t, broker, "consumer")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, err := client.Put(ctx, storageapi.Record{Collection: "demo/items", Data: json.RawMessage(`{}`)})
		require.NoError(t, err)
	}
	count, err := client.Count(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
}
