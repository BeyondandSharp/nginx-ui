package storage

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

func TestBrokerSnapshot(t *testing.T) {
	broker := NewBroker()
	require.NoError(t, broker.Register(NewMemoryProvider("demo/items")))
	require.NoError(t, broker.Register(NewMemoryProvider("demo/other")))
	broker.Grant("consumer", "demo/items", "demo/missing")
	broker.GrantSecrets("consumer")
	broker.SetPublisher(func(storageapi.Collection, string, string, uint64) {})

	snapshot := broker.Snapshot()
	require.Len(t, snapshot.Collections, 2)
	require.Equal(t, storageapi.Collection("demo/items"), snapshot.Collections[0].Collection)
	require.Contains(t, snapshot.Collections[0].Operations, storageapi.OpPut)
	require.Len(t, snapshot.Grants, 1)
	require.True(t, snapshot.Grants[0].Secrets)
	require.Equal(t, []string{"consumer:demo/missing"}, snapshot.MissingGrants)
	require.True(t, snapshot.Publisher)
}
