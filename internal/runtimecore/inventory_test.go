package runtimecore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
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
	snippetsDir := filepath.Join(configDir, "snippets")
	accessDir := filepath.Join(configDir, "nginx-ui", "access")
	certDir := filepath.Join(dir, "certs")
	for _, path := range []string{sitesAvailable, sitesEnabled, streamsAvailable, streamsEnabled, snippetsDir, accessDir, certDir} {
		require.NoError(t, os.MkdirAll(path, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(sitesAvailable, "example.com"), []byte("server{}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(streamsAvailable, "stream.conf"), []byte("stream{}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(snippetsDir, "headers.conf"), []byte("add_header X 1;"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(accessDir, "office.conf"), []byte("allow 1.2.3.4;"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(certDir, "example.crt"), []byte("cert"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(sitesAvailable, "example.com"), filepath.Join(sitesEnabled, "example.com")))

	core, err := New(Config{
		DataDir:  filepath.Join(dir, "data"),
		CertDirs: []string{certDir},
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

	require.NoError(t, core.store.RecordApplied([]agentapi.FileState{{
		Path: filepath.Join(sitesAvailable, "example.com"), SHA256: "different", Size: 7,
	}}, time.Now(), "test"))

	inventory, err := core.ScanInventory(context.Background())
	require.NoError(t, err)
	require.Len(t, inventory.Entries, 5)

	byName := make(map[string]agentapi.InventoryEntry, len(inventory.Entries))
	for _, entry := range inventory.Entries {
		byName[entry.Name] = entry
	}
	site := byName["example.com"]
	require.Equal(t, "site", site.Kind)
	require.True(t, site.Enabled)
	require.Equal(t, "0644", site.Mode)
	require.NotEmpty(t, site.SHA256)
	require.True(t, site.Managed)
	require.True(t, site.Drifted)
	require.Equal(t, "different", site.AppliedSHA256)

	stream := byName["stream.conf"]
	require.Equal(t, "stream", stream.Kind)
	require.False(t, stream.Enabled)
	require.False(t, stream.Managed)
	require.Equal(t, "snippet", byName["headers.conf"].Kind)
	require.Equal(t, "access_list", byName["office.conf"].Kind)
	require.Equal(t, "certificate", byName["example.crt"].Kind)

	stored, err := core.store.Inventory()
	require.NoError(t, err)
	require.Len(t, stored, 5)
}
