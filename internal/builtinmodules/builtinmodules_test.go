package builtinmodules

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAllIncludesSharedHelperModules(t *testing.T) {
	names := make(map[string]bool)
	for _, module := range All() {
		names[module.Manifest().Name] = true
	}
	for _, want := range []string{
		"helper-strings", "nginx-canonical-paths", "transport-http-client",
		"module-kit-http", "module-api-server", "module-artifact-worker",
		"websocket-core", "route-dispatch", "selfcheck-includes", "ui-shared-helpers",
	} {
		require.True(t, names[want], "builtin module %q is not registered", want)
	}
}
