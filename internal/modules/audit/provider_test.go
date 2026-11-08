package auditmodule

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

// testClient registers a fresh read-only audit provider and returns a client
// granted both collections, so package state and the process broker do not leak
// between tests.
func testClient(t *testing.T) storageapi.Store {
	t.Helper()
	broker := storage.NewBroker()
	require.NoError(t, broker.Register(NewProvider()))
	broker.Grant("audit-test", EventsCollection, ModuleActionsCollection)
	client, err := broker.Client("audit-test", nil)
	require.NoError(t, err)
	return client
}

func storageCode(t *testing.T, err error) string {
	t.Helper()
	var storageErr *storageapi.Error
	require.True(t, errors.As(err, &storageErr), "expected a storage error, got %v", err)
	return storageErr.Code
}

func decodeEvent(t *testing.T, record storageapi.Record) Entry {
	t.Helper()
	var entry Entry
	require.NoError(t, json.Unmarshal(record.Data, &entry))
	return entry
}

func TestProviderListsEventsNewestFirstWithCursor(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	SetEnabled(true)
	t.Cleanup(func() { SetEnabled(false) })
	client := testClient(t)
	ctx := context.Background()
	now := time.Now().UTC()
	Record(Entry{Time: now.Add(-2 * time.Minute), Method: "POST", Path: "/api/a", UserID: "1"})
	Record(Entry{Time: now.Add(-time.Minute), Method: "PUT", Path: "/api/b", UserID: "1"})
	Record(Entry{Time: now, Method: "DELETE", Path: "/api/c", UserID: "2"})

	page, err := client.List(ctx, storageapi.Query{Collection: EventsCollection, Limit: 2})
	require.NoError(t, err)
	require.Len(t, page.Records, 2)
	require.NotEmpty(t, page.Next)
	require.Equal(t, "DELETE", decodeEvent(t, page.Records[0]).Method)
	require.Equal(t, "PUT", decodeEvent(t, page.Records[1]).Method)

	second, err := client.List(ctx, storageapi.Query{Collection: EventsCollection, Limit: 2, Cursor: page.Next})
	require.NoError(t, err)
	require.Len(t, second.Records, 1)
	require.Empty(t, second.Next)
	require.Equal(t, "/api/a", decodeEvent(t, second.Records[0]).Path)

	count, err := client.Count(ctx, storageapi.Query{Collection: EventsCollection})
	require.NoError(t, err)
	require.Equal(t, int64(3), count)

	// A record ID is its position in the newest-first list.
	record, err := client.Get(ctx, EventsCollection, "0")
	require.NoError(t, err)
	require.Equal(t, "DELETE", decodeEvent(t, record).Method)
	_, err = client.Get(ctx, EventsCollection, "99")
	require.Equal(t, storageapi.CodeNotFound, storageCode(t, err))
}

func TestProviderFiltersEvents(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	SetEnabled(true)
	t.Cleanup(func() { SetEnabled(false) })
	client := testClient(t)
	ctx := context.Background()
	now := time.Now().UTC()
	Record(Entry{Time: now.Add(-3 * time.Minute), Method: "POST", Path: "/api/sites", UserID: "1"})
	Record(Entry{Time: now.Add(-2 * time.Minute), Method: "PUT", Path: "/api/settings", UserID: "2"})
	Record(Entry{Time: now.Add(-time.Minute), Method: "POST", Path: "/api/certs", UserID: "1"})

	list := func(where string) []Entry {
		t.Helper()
		page, err := client.List(ctx, storageapi.Query{
			Collection: EventsCollection, Where: json.RawMessage(where),
		})
		require.NoError(t, err)
		entries := make([]Entry, 0, len(page.Records))
		for _, record := range page.Records {
			entries = append(entries, decodeEvent(t, record))
		}
		return entries
	}

	posts := list(`{"method":"post"}`)
	require.Len(t, posts, 2)
	require.Equal(t, "/api/certs", posts[0].Path)

	require.Len(t, list(`{"user_id":"2"}`), 1)
	require.Len(t, list(`{"path":"settings"}`), 1)
	require.Len(t, list(`{"method":"POST","user_id":"1","path":"sites"}`), 1)

	since := now.Add(-90 * time.Second).Format(time.RFC3339Nano)
	require.Len(t, list(`{"since":"`+since+`"}`), 1)

	// The broker surfaces the provider's semantic error to the consumer.
	_, err := client.List(ctx, storageapi.Query{
		Collection: EventsCollection, Where: json.RawMessage(`{"since":"yesterday"}`),
	})
	require.Equal(t, storageapi.CodeUnsupported, storageCode(t, err))
}

func TestProviderListsModuleActionsNewestFirst(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	client := testClient(t)
	ctx := context.Background()
	moduleaudit.Record("dns-node", "dns.records.list")
	moduleaudit.Record("acme-node", "acme.issue")

	page, err := client.List(ctx, storageapi.Query{Collection: ModuleActionsCollection, Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	require.NotEmpty(t, page.Next)
	var entry moduleaudit.Entry
	require.NoError(t, json.Unmarshal(page.Records[0].Data, &entry))
	require.Equal(t, "acme.issue", entry.Action)

	second, err := client.List(ctx, storageapi.Query{
		Collection: ModuleActionsCollection, Limit: 1, Cursor: page.Next,
	})
	require.NoError(t, err)
	require.Len(t, second.Records, 1)
	require.NoError(t, json.Unmarshal(second.Records[0].Data, &entry))
	require.Equal(t, "dns-node", entry.Module)

	count, err := client.Count(ctx, storageapi.Query{Collection: ModuleActionsCollection})
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
}

// TestProviderRejectsWrites proves the audit trail cannot be changed through
// the storage contract: the operations list excludes writes, so the broker
// answers unsupported before the provider runs.
func TestProviderRejectsWrites(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	client := testClient(t)
	ctx := context.Background()

	_, err := client.Put(ctx, storageapi.Record{
		Collection: EventsCollection, Data: json.RawMessage(`{"method":"POST"}`),
	})
	require.Equal(t, storageapi.CodeUnsupported, storageCode(t, err))

	_, err = client.Put(ctx, storageapi.Record{
		Collection: ModuleActionsCollection, Data: json.RawMessage(`{"module":"x","action":"y"}`),
	})
	require.Equal(t, storageapi.CodeUnsupported, storageCode(t, err))

	err = client.Delete(ctx, EventsCollection, "0", nil)
	require.Equal(t, storageapi.CodeUnsupported, storageCode(t, err))

	err = client.Batch(ctx, "audit-batch", []storageapi.Mutation{{
		Collection: EventsCollection, Op: storageapi.OpDelete, ID: "0",
	}})
	require.Equal(t, storageapi.CodeUnsupported, storageCode(t, err))
}

func TestBootstrapEnablesRecordingAndRegistersProvider(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	t.Cleanup(func() { SetEnabled(false) })

	require.NoError(t, Bootstrap())
	require.True(t, Enabled(), "recording is core-owned and must start with the kernel")
	// Bootstrap is idempotent: the kernel may retry it after a database race.
	require.NoError(t, Bootstrap())

	broker := storage.DefaultBroker()
	broker.Grant("audit-bootstrap-test", EventsCollection)
	client, err := broker.Client("audit-bootstrap-test", []storageapi.Collection{EventsCollection})
	require.NoError(t, err)
	_, err = client.List(context.Background(), storageapi.Query{Collection: EventsCollection})
	require.NoError(t, err, "the process broker must serve the audit provider after bootstrap")
}
