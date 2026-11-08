package runtimecore

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/runtimecore/nginxc"
	"github.com/stretchr/testify/require"
)

func TestScanInventory(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, "nginx")
	sitesAvailable := filepath.Join(configDir, "sites-available")
	sitesEnabled := filepath.Join(configDir, "sites-enabled")
	streamsAvailable := filepath.Join(configDir, "streams-available")
	streamsEnabled := filepath.Join(configDir, "streams-enabled")
	for _, path := range []string{sitesAvailable, sitesEnabled, streamsAvailable, streamsEnabled} {
		require.NoError(t, os.MkdirAll(path, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(sitesAvailable, "example.com"), []byte("server{}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(streamsAvailable, "stream.conf"), []byte("stream{}"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(sitesAvailable, "example.com"), filepath.Join(sitesEnabled, "example.com")))

	core, err := New(Config{
		DataDir: filepath.Join(dir, "data"),
		Nginx: nginxc.Config{
			ConfigDir:           configDir,
			SitesAvailableDir:   sitesAvailable,
			SitesEnabledDir:     sitesEnabled,
			StreamsAvailableDir: streamsAvailable,
			StreamsEnabledDir:   streamsEnabled,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = core.Close() })

	inventory, err := core.ScanInventory(context.Background())
	require.NoError(t, err)
	require.Len(t, inventory.Entries, 2)

	site := inventory.Entries[0]
	require.Equal(t, "site", site.Kind)
	require.Equal(t, "example.com", site.Name)
	require.True(t, site.Enabled)
	require.Equal(t, "0644", site.Mode)
	require.NotEmpty(t, site.SHA256)

	stream := inventory.Entries[1]
	require.Equal(t, "stream", stream.Kind)
	require.False(t, stream.Enabled)

	stored, err := core.store.Inventory()
	require.NoError(t, err)
	require.Len(t, stored, 2)
}
