package plugins

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

func TestStorageEnvForArtifactModule(t *testing.T) {
	manifest := agentapi.ModuleManifest{
		Name:         "demo-artifact",
		Permissions:  []string{"database", "secrets"},
		Capabilities: []string{"store:demo/items"},
	}
	env, err := storageEnvFor(manifest)
	require.NoError(t, err)
	require.NotEmpty(t, env["NGINX_UI_STORAGE_ENDPOINT"])
	require.NotEmpty(t, env["NGINX_UI_STORAGE_TOKEN"])
	require.Equal(t, "demo/items", env["NGINX_UI_STORAGE_COLLECTIONS"])
}

func TestStorageEnvSkipsModulesWithoutGrant(t *testing.T) {
	env, err := storageEnvFor(agentapi.ModuleManifest{
		Name: "plain", Permissions: []string{"http"},
	})
	require.NoError(t, err)
	require.Empty(t, env)
}
