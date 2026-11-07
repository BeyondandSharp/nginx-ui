package coremodules

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

type lifecycleBuiltin struct {
	manifest agentapi.ModuleManifest
	mu       sync.Mutex
	starts   int
	stops    int
}

func (b *lifecycleBuiltin) Manifest() agentapi.ModuleManifest { return b.manifest }

func (b *lifecycleBuiltin) Start(context.Context) error {
	b.mu.Lock()
	b.starts++
	b.mu.Unlock()
	return nil
}

func (b *lifecycleBuiltin) Stop(context.Context) error {
	b.mu.Lock()
	b.stops++
	b.mu.Unlock()
	return nil
}

func (b *lifecycleBuiltin) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.stops
}

func newLifecycleBuiltin(name string) *lifecycleBuiltin {
	return &lifecycleBuiltin{manifest: agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "builtin.v1",
		Runtime: "builtin", Builtin: true, Permissions: []string{"http"},
	}}
}

func TestHostDrivesBuiltinLifecycle(t *testing.T) {
	root := t.TempDir()
	builtin := newLifecycleBuiltin("demo-service")
	host, err := New(Config{Root: root, Builtins: []Builtin{builtin}})
	require.NoError(t, err)

	starts, stops := builtin.counts()
	require.Equal(t, 1, starts, "an enabled builtin starts once at construction")
	require.Zero(t, stops)
	require.True(t, BuiltinEnabled(root, "demo-service"))

	require.NoError(t, host.SetEnabled("demo-service", false))
	starts, stops = builtin.counts()
	require.Equal(t, 1, starts)
	require.Equal(t, 1, stops, "disabling stops the service")
	require.False(t, BuiltinEnabled(root, "demo-service"))

	require.NoError(t, host.SetEnabled("demo-service", true))
	starts, stops = builtin.counts()
	require.Equal(t, 2, starts, "re-enabling starts the service again")
	require.Equal(t, 1, stops)

	removed, err := host.Uninstall("demo-service", false)
	require.NoError(t, err)
	require.Equal(t, []string{"demo-service"}, removed)
	starts, stops = builtin.counts()
	require.Equal(t, 2, starts)
	require.Equal(t, 2, stops, "uninstalling stops the service")
	require.False(t, BuiltinEnabled(root, "demo-service"))

	// A fresh host reads the persisted state and leaves the stopped service off.
	reloaded := newLifecycleBuiltin("demo-service")
	_, err = New(Config{Root: root, Builtins: []Builtin{reloaded}})
	require.NoError(t, err)
	starts, stops = reloaded.counts()
	require.Zero(t, starts)
	require.Zero(t, stops)
}

func TestBuiltinEnabledDefaultsToEnabled(t *testing.T) {
	root := t.TempDir()
	require.True(t, BuiltinEnabled(root, "log-store"), "a missing state file keeps builtins enabled")

	require.NoError(t, os.WriteFile(filepath.Join(root, "state.json"), []byte("{invalid"), 0o600))
	require.True(t, BuiltinEnabled(root, "log-store"), "an unreadable state keeps builtins enabled")
}
