// Package settingsmodule is the built-in settings module. It owns the settings
// center API and runs inside the core process, so it can read and write the
// core settings store directly. The module host still tracks it like any other
// module: it appears in the registry and its navigation metadata, and the
// operator cannot uninstall it because every instance needs a settings center.
package settingsmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host, the registry and the
// frontend.
const Name = "settings"

// Module is the built-in settings module.
type Module struct{}

// New returns the settings module.
func New() *Module {
	return &Module{}
}

// Manifest describes the settings module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/preference"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Mandatory:   true,
		Permissions: []string{"http"},
		Provides:    []string{"settings"},
	}
}

// Mount registers the settings routes on the authenticated, proxy-aware group.
// Each route adds its own step-up guards.
func (Module) Mount(points coremodules.MountPoints) {
	InitRouter(points.Proxy)
}
