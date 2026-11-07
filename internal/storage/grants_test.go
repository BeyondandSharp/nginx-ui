package storage

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

func TestGrantsFromManifest(t *testing.T) {
	manifest := agentapi.ModuleManifest{
		Name:         "consumer",
		Permissions:  []string{"database", "secrets"},
		Capabilities: []string{"store:demo/items", "store:demo/other"},
		Provides:     []string{"store:demo/items", "demo"},
	}
	grants := GrantsFromManifest(manifest)
	require.Equal(t, []storageapi.Collection{"demo/items", "demo/other"}, grants)
	require.True(t, GrantsSecrets(manifest))

	noPermission := agentapi.ModuleManifest{
		Name: "no-grant", Capabilities: []string{"store:demo/items"},
	}
	require.Empty(t, GrantsFromManifest(noPermission))

	noStore := agentapi.ModuleManifest{
		Name: "plain", Permissions: []string{"database"}, Capabilities: []string{"demo"},
	}
	require.Empty(t, GrantsFromManifest(noStore))
	require.False(t, GrantsSecrets(noStore))
}
