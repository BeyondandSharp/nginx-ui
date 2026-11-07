// Package auditmodule is the built-in audit module. It owns the local audit
// store, the request audit read API and the sensitive module-action read API.
package auditmodule

import (
	"context"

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

// Start enables request recording while the module is enabled.
func (Module) Start(context.Context) error {
	SetEnabled(true)
	return nil
}

// Stop disables request recording when the module is disabled or removed.
func (Module) Stop(context.Context) error {
	SetEnabled(false)
	return nil
}

// Mount registers the audit read endpoints on the proxy group.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
	}
}
