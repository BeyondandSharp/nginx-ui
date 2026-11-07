package coremodules

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

func TestValidateBuiltinCapabilityScopes(t *testing.T) {
	base := agentapi.ModuleManifest{
		Name: "demo", Version: "1.0.0", APIVersion: "builtin.v1",
		Runtime: "builtin", Builtin: true, Permissions: []string{"http"},
		Capabilities: []string{"files"},
	}

	valid := base
	valid.CapabilityScopes = map[string]string{"files": "local"}
	require.NoError(t, validateBuiltinManifest(valid))

	validNode := base
	validNode.CapabilityScopes = map[string]string{"files": "node"}
	require.NoError(t, validateBuiltinManifest(validNode))

	invalidScope := base
	invalidScope.CapabilityScopes = map[string]string{"files": "remote"}
	require.Error(t, validateBuiltinManifest(invalidScope))

	undeclared := base
	undeclared.CapabilityScopes = map[string]string{"logs": "node"}
	require.Error(t, validateBuiltinManifest(undeclared))
}
