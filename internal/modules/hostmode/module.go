// Package hostmode is the built-in host-mode module. It owns the host setup
// wizard: SSH key management, target discovery, connection tests and host key
// trust. The SSH transport service stays in the core.
package hostmode

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host and the registry.
const Name = "host-mode"

// Module is the built-in host-mode module.
type Module struct{}

// New returns the host-mode module.
func New() *Module {
	return &Module{}
}

// Manifest describes the host-mode module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/preference/nginx-host-setup"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http", "secrets"},
		Provides:         []string{"host-mode"},
		Capabilities:     []string{"files"},
		CapabilityScopes: map[string]string{"files": "local"},
	}
}

// Mount registers the host setup wizard on the proxy-aware group; a
// controller configuring a child node arrives here signed as that node.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
	}
}
