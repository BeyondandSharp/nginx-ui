package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/stretchr/testify/require"
)

// TestLegacyFileModulesAreRetired covers the upgrade path: the two artifacts
// that the files module replaced must not linger in the registry.
func TestLegacyFileModulesAreRetired(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	root := filepath.Join(t.TempDir(), "plugins")
	t.Setenv("NGINX_UI_PLUGINS_DIR", root)

	seed, err := coremodules.New(coremodules.Config{Root: root})
	require.NoError(t, err)
	artifact := []byte("legacy-binary")
	sum := sha256.Sum256(artifact)
	checksum := hex.EncodeToString(sum[:])
	for _, name := range []string{"nginx-files", "nginx-apply", "nginx-performance", "nginx-log", "nginx-acme"} {
		_, err := seed.InstallArtifact(context.Background(), agentapi.ModuleManifest{
			Name: name, Version: "1.0.0", APIVersion: "action.v1",
			Entry: name, SHA256: checksum,
		}, artifact)
		require.NoError(t, err)
	}

	resetHostForTest()
	host, err := getHost()
	require.NoError(t, err)
	for _, name := range []string{"nginx-files", "nginx-apply", "nginx-performance", "nginx-log", "nginx-acme"} {
		_, exists := host.Status(name)
		require.False(t, exists, "legacy module %q survived the upgrade", name)
	}
	_, exists := host.Status("files")
	require.False(t, exists, "files installs on demand")
}
