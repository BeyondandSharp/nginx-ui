package sharedhelpers_test

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/sharedhelpers"
	"github.com/stretchr/testify/require"
)

func TestSharedHelperModulesRegisterAndToggle(t *testing.T) {
	host, err := coremodules.New(coremodules.Config{Root: t.TempDir(), Builtins: sharedhelpers.All()})
	require.NoError(t, err)

	names := make([]string, 0, len(sharedhelpers.All()))
	for _, builtin := range sharedhelpers.All() {
		manifest := builtin.Manifest()
		names = append(names, manifest.Name)

		state, ok := host.Status(manifest.Name)
		require.True(t, ok)
		require.True(t, state.Builtin)
		require.True(t, state.Installed)
		require.True(t, state.Enabled)
		require.False(t, state.Mandatory)
		require.Equal(t, manifest.Description, state.Description)
		require.Equal(t, manifest.Features, state.Features)
	}
	require.ElementsMatch(t, []string{
		"helper-strings", "nginx-canonical-paths", "transport-http-client",
		"module-kit-http", "module-api-server", "module-artifact-worker",
		"websocket-core", "route-dispatch", "selfcheck-includes", "ui-shared-helpers",
	}, names)

	// Builtin modules stay compiled in: uninstall only clears their registry
	// state, and enabling installs them again.
	require.NoError(t, host.Disable("helper-strings"))
	state, ok := host.Status("helper-strings")
	require.True(t, ok)
	require.False(t, state.Installed)

	require.NoError(t, host.SetEnabled("helper-strings", true))
	state, ok = host.Status("helper-strings")
	require.True(t, ok)
	require.True(t, state.Installed)
	require.True(t, state.Enabled)
}
