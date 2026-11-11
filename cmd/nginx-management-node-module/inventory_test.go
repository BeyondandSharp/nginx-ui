package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestProtocolInventoryList serves the node inventory action over the protocol:
// the node scans its nginx tree and reports every kind with the agent shape.
func TestProtocolInventoryList(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	require.NoError(t, os.MkdirAll(filepath.Join(fixture.nginxDir, "ssl"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(fixture.nginxDir, "ssl", "example.pem"), []byte("cert\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(fixture.nginxDir, "nginx-ui", "access", "office.conf"), []byte("deny all;\n"), 0o644))

	responses := runProtocol(t, fixture.workerGetenv, requestLine(t, "inventory.list", map[string]any{"node_key": "7"}))
	require.Len(t, responses, 1)
	response := responses[0]
	require.Equal(t, true, response["ok"], response)

	entries, ok := response["entries"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, entries)

	byKind := make(map[string][]map[string]any, len(entries))
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		require.True(t, ok)
		kind, ok := entry["kind"].(string)
		require.True(t, ok)
		byKind[kind] = append(byKind[kind], entry)
	}
	require.Len(t, byKind["site"], 1)
	require.Len(t, byKind["stream"], 1)
	require.Len(t, byKind["snippet"], 1)
	require.Len(t, byKind["access_list"], 1)
	require.Len(t, byKind["certificate"], 1)

	site := byKind["site"][0]
	require.Equal(t, filepath.Join(fixture.nginxDir, "sites-available", "example.com"), site["path"])
	require.Equal(t, true, site["enabled"])
	require.Equal(t, "site", site["kind"])
	require.NotEmpty(t, site["sha256"])
	require.NotZero(t, site["mod_time"])

	certificate := byKind["certificate"][0]
	require.Equal(t, filepath.Join(fixture.nginxDir, "ssl", "example.pem"), certificate["path"])
}

// TestProtocolInventoryListEmptyTree keeps a node without an nginx tree
// answerable: a missing configuration directory is an empty inventory.
func TestProtocolInventoryListEmptyTree(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	for _, sub := range []string{
		"sites-available", "sites-enabled", "streams-available", "streams-enabled",
		"snippets", "nginx-ui/access",
	} {
		require.NoError(t, os.RemoveAll(filepath.Join(fixture.nginxDir, sub)))
	}

	responses := runProtocol(t, fixture.workerGetenv, requestLine(t, "inventory.list", map[string]any{"node_key": "7"}))
	require.Len(t, responses, 1)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.Equal(t, []any{}, responses[0]["entries"])
}
