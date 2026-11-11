package siteimport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/stretchr/testify/require"
)

func TestInventoryAllRunsLocalNodeActionWithoutSeeding(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionInventoryList] = []byte(`{"ok":true,"entries":[
		{"name":"example.com","path":"/etc/nginx/sites-available/example.com","kind":"site","enabled":true,"size":12,"mode":"0644","mod_time":"2026-01-02T03:04:05Z","sha256":"abc"},
		{"name":"example.pem","path":"/etc/nginx/ssl/example.pem","kind":"certificate","enabled":true}
	]}`)
	client, ensured := newTestClient(runner, nil)

	entries, err := client.InventoryAll(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.Equal(t, agentapi.InventoryEntry{
		Name: "example.com", Path: "/etc/nginx/sites-available/example.com",
		Kind: "site", Enabled: true, Size: 12, Mode: "0644",
		ModTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), SHA256: "abc",
	}, entries[0])
	require.Equal(t, "certificate", entries[1].Kind)
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 1, "an inventory read does not seed the node database")
	require.Equal(t, ActionInventoryList, calls[0].action)
	require.Equal(t, ModuleName, calls[0].name)
	require.Equal(t, nodeseed.LocalNodeKey, calls[0].params["node_key"])
}

func TestInventoryAllReportsEmptyList(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionInventoryList] = []byte(`{"ok":true}`)
	client, _ := newTestClient(runner, nil)

	entries, err := client.InventoryAll(context.Background())
	require.NoError(t, err)
	require.NotNil(t, entries)
	require.Empty(t, entries)
}

func TestInventoryAllRequiresOK(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionInventoryList] = []byte(`{"entries":[]}`)
	client, _ := newTestClient(runner, nil)

	_, err := client.InventoryAll(context.Background())
	require.ErrorContains(t, err, "without ok")
}

func TestInventoryAllReportsModuleFailure(t *testing.T) {
	runner := newFakeRunner()
	runner.actionErr = errors.New("module worker exited")
	client, _ := newTestClient(runner, nil)

	_, err := client.InventoryAll(context.Background())
	require.ErrorContains(t, err, "run "+ActionInventoryList+" on node 0")
	require.ErrorContains(t, err, "module worker exited")
}
