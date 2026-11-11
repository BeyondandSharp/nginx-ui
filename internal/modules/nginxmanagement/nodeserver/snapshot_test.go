package nodeserver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

func TestSnapshotEmptyDatabase(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	snapshot, err := store.Snapshot(context.Background())
	require.NoError(t, err)
	require.True(t, snapshot.OK)
	require.NotNil(t, snapshot.Sites)
	require.NotNil(t, snapshot.Streams)
	require.NotNil(t, snapshot.AccessLists)
	require.NotNil(t, snapshot.UpstreamConfigs)
	require.Empty(t, snapshot.Sites)
	require.Empty(t, snapshot.Streams)
	require.Empty(t, snapshot.AccessLists)
	require.Empty(t, snapshot.UpstreamConfigs)

	encoded, err := json.Marshal(snapshot)
	require.NoError(t, err)
	for _, key := range []string{`"sites":[]`, `"streams":[]`, `"access_lists":[]`, `"upstream_configs":[]`} {
		require.Contains(t, string(encoded), key, "empty lists keep the JSON array shape")
	}
}

func TestSnapshotReturnsNodeRecords(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	require.NoError(t, store.DB().Create(&model.Site{
		Path:          "sites-available/example.com",
		Description:   "example",
		Advanced:      true,
		NamespaceID:   5,
		SyncNodeIDs:   []uint64{7, 9},
		RemoteEnabled: true,
		ManagedBy:     "ingress:demo",
	}).Error)
	require.NoError(t, store.DB().Create(&model.Stream{
		Path:          "streams-available/app.conf",
		Advanced:      true,
		NamespaceID:   5,
		SyncNodeIDs:   []uint64{7},
		RemoteEnabled: true,
	}).Error)
	require.NoError(t, store.DB().Create(&model.AccessList{
		Name:     "allow",
		Slug:     "allow",
		Fallback: model.AccessFallbackDeny,
		Rules:    []model.AccessRule{{Type: model.AccessRuleAllow, Value: "10.0.0.0/8"}},
	}).Error)
	require.NoError(t, store.DB().Create(&model.UpstreamConfig{Socket: "127.0.0.1:8080", Enabled: true}).Error)

	snapshot, err := store.Snapshot(context.Background())
	require.NoError(t, err)
	require.Len(t, snapshot.Sites, 1)
	site := snapshot.Sites[0]
	require.Equal(t, "sites-available/example.com", site.Path)
	require.Equal(t, "example", site.Description)
	require.True(t, site.Advanced)
	require.Equal(t, uint64(5), site.NamespaceID)
	require.Equal(t, []uint64{7, 9}, site.SyncNodeIDs)
	require.True(t, site.RemoteEnabled)
	require.Equal(t, "ingress:demo", site.ManagedBy)

	require.Len(t, snapshot.Streams, 1)
	require.Equal(t, "streams-available/app.conf", snapshot.Streams[0].Path)
	require.Equal(t, uint64(5), snapshot.Streams[0].NamespaceID)
	require.Equal(t, []uint64{7}, snapshot.Streams[0].SyncNodeIDs)
	require.True(t, snapshot.Streams[0].RemoteEnabled)

	require.Len(t, snapshot.AccessLists, 1)
	require.Equal(t, "allow", snapshot.AccessLists[0].Slug)
	require.Equal(t, model.AccessFallbackDeny, snapshot.AccessLists[0].Fallback)
	require.Len(t, snapshot.AccessLists[0].Rules, 1)
	require.Equal(t, "10.0.0.0/8", snapshot.AccessLists[0].Rules[0].Value)

	require.Len(t, snapshot.UpstreamConfigs, 1)
	require.Equal(t, "127.0.0.1:8080", snapshot.UpstreamConfigs[0].Socket)
	require.True(t, snapshot.UpstreamConfigs[0].Enabled)

	// No record carries file contents or certificate material.
	encoded, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "content")
	require.NotContains(t, string(encoded), "private_key")
}

func TestSnapshotOrdersRecordsByID(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	// The ids are assigned in insertion order; the paths are deliberately
	// reverse-alphabetical so an id ordering is distinguishable from a path
	// ordering.
	for _, path := range []string{"sites-available/zz-first", "sites-available/aa-second", "sites-available/mm-third"} {
		require.NoError(t, store.DB().Create(&model.Site{Path: path}).Error)
	}

	first, err := store.Snapshot(context.Background())
	require.NoError(t, err)
	require.Len(t, first.Sites, 3)
	require.Equal(t, "sites-available/zz-first", first.Sites[0].Path)
	require.Equal(t, "sites-available/aa-second", first.Sites[1].Path)
	require.Equal(t, "sites-available/mm-third", first.Sites[2].Path)
	require.Less(t, first.Sites[0].ID, first.Sites[1].ID)
	require.Less(t, first.Sites[1].ID, first.Sites[2].ID)

	second, err := store.Snapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, first, second, "two calls on the same database return the same snapshot")
}
