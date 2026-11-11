package nodeserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

// inventoryByPath indexes an inventory result by entry path.
func inventoryByPath(entries []agentapi.InventoryEntry) map[string]agentapi.InventoryEntry {
	byPath := make(map[string]agentapi.InventoryEntry, len(entries))
	for _, entry := range entries {
		byPath[entry.Path] = entry
	}
	return byPath
}

// requireInventoryOrder asserts the deterministic kind-then-name order.
func requireInventoryOrder(t *testing.T, entries []agentapi.InventoryEntry) {
	t.Helper()
	for index := 1; index < len(entries); index++ {
		previous, current := entries[index-1], entries[index]
		if previous.Kind != current.Kind {
			require.Less(t, previous.Kind, current.Kind, "entries must be ordered by kind")
			continue
		}
		require.LessOrEqual(t, previous.Name, current.Name, "entries of one kind must be ordered by name")
	}
}

// requireInventoryFileMeta asserts the file metadata fields the agent
// inventory reports.
func requireInventoryFileMeta(t *testing.T, entry agentapi.InventoryEntry, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(content)

	require.Equal(t, info.Size(), entry.Size)
	require.Equal(t, fmt.Sprintf("0%03o", info.Mode().Perm()), entry.Mode)
	require.Equal(t, info.ModTime().UTC(), entry.ModTime)
	require.Equal(t, hex.EncodeToString(sum[:]), entry.SHA256)
	require.False(t, entry.Managed, "a node inventory read has no applied state")
	require.False(t, entry.Drifted)
	require.Empty(t, entry.AppliedSHA256)
}

func TestInventoryListEmptyTree(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	for _, sub := range []string{
		"sites-available", "sites-enabled", "streams-available", "streams-enabled",
		"snippets", "nginx-ui/access",
	} {
		require.NoError(t, os.RemoveAll(filepath.Join(fixture.nginxDir, sub)))
	}

	result, err := store.InventoryList(context.Background())
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotNil(t, result.Entries)
	require.Empty(t, result.Entries)
}

func TestInventoryListScansEveryKind(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(fixture.nginxDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	write("sites-available/disabled.example", "server { listen 81; }\n")
	write("streams-available/disabled.conf", "server { listen 9100; }\n")
	write("nginx-ui/access/office.conf", "allow 10.0.0.0/8;\ndeny all;\n")
	write("ssl/example.com.pem", "-----BEGIN CERTIFICATE-----\n")
	write("ssl/example.com.key", "-----BEGIN PRIVATE KEY-----\n")
	// A nested directory is not part of the one-level inventory scan.
	write("ssl/nested/ignored.pem", "-----BEGIN CERTIFICATE-----\n")

	result, err := store.InventoryList(context.Background())
	require.NoError(t, err)
	require.True(t, result.OK)

	byPath := inventoryByPath(result.Entries)
	require.Len(t, byPath, 8, "one entry per inventoried file: %v", result.Entries)
	require.NotContains(t, byPath, filepath.Join(fixture.nginxDir, "ssl", "nested", "ignored.pem"))

	sitePath := filepath.Join(fixture.nginxDir, "sites-available", "example.com")
	site := byPath[sitePath]
	require.Equal(t, "site", site.Kind)
	require.Equal(t, "example.com", site.Name)
	require.True(t, site.Enabled)
	requireInventoryFileMeta(t, site, sitePath)

	disabledSitePath := filepath.Join(fixture.nginxDir, "sites-available", "disabled.example")
	disabledSite := byPath[disabledSitePath]
	require.Equal(t, "site", disabledSite.Kind)
	require.False(t, disabledSite.Enabled)
	requireInventoryFileMeta(t, disabledSite, disabledSitePath)

	streamPath := filepath.Join(fixture.nginxDir, "streams-available", "app.conf")
	stream := byPath[streamPath]
	require.Equal(t, "stream", stream.Kind)
	require.True(t, stream.Enabled)
	requireInventoryFileMeta(t, stream, streamPath)

	disabledStreamPath := filepath.Join(fixture.nginxDir, "streams-available", "disabled.conf")
	disabledStream := byPath[disabledStreamPath]
	require.Equal(t, "stream", disabledStream.Kind)
	require.False(t, disabledStream.Enabled)

	snippetPath := filepath.Join(fixture.nginxDir, "snippets", "example.conf")
	snippetEntry := byPath[snippetPath]
	require.Equal(t, "snippet", snippetEntry.Kind)
	require.True(t, snippetEntry.Enabled)
	requireInventoryFileMeta(t, snippetEntry, snippetPath)

	accessPath := filepath.Join(fixture.nginxDir, "nginx-ui", "access", "office.conf")
	accessEntry := byPath[accessPath]
	require.Equal(t, "access_list", accessEntry.Kind)
	require.True(t, accessEntry.Enabled)
	requireInventoryFileMeta(t, accessEntry, accessPath)

	certPath := filepath.Join(fixture.nginxDir, "ssl", "example.com.pem")
	certEntry := byPath[certPath]
	require.Equal(t, "certificate", certEntry.Kind)
	require.True(t, certEntry.Enabled)
	requireInventoryFileMeta(t, certEntry, certPath)
	require.Contains(t, byPath, filepath.Join(fixture.nginxDir, "ssl", "example.com.key"))

	requireInventoryOrder(t, result.Entries)
	require.Equal(t, "access_list", result.Entries[0].Kind, "kinds are sorted alphabetically")
}

func TestInventoryListBoundsEntries(t *testing.T) {
	store, fixture := openSiteImportStore(t)
	snippetsDir := filepath.Join(fixture.nginxDir, "snippets")
	const extra = 2005
	for index := 0; index < extra; index++ {
		name := filepath.Join(snippetsDir, fmt.Sprintf("filler-%04d.conf", index))
		require.NoError(t, os.WriteFile(name, []byte("# filler\n"), 0o644))
	}

	result, err := store.InventoryList(context.Background())
	require.NoError(t, err)
	require.Len(t, result.Entries, inventoryMaxEntries)
	requireInventoryOrder(t, result.Entries)
}
