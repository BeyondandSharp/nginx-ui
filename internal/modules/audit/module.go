// Package auditmodule is the built-in audit module. It owns the audit read
// surface for sensitive module actions. General request auditing and its local
// store are still core platform work.
package auditmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host and the registry.
const Name = "audit"

// Module is the built-in audit module.
type Module struct{}

// New returns the audit module.
func New() *Module {
	return &Module{}
}

// Manifest describes the audit module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http"},
		Provides:    []string{"audit"},
	}
}

// Mount registers the audit read endpoints on the proxy group.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
	}
}
