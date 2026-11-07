// Package licensemodule is the built-in license module. It owns the license
// inventory API: the open source component licenses reported to the about page.
package licensemodule

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	licensestore "github.com/0xJacky/Nginx-UI/internal/modules/license/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
)

// Name is the stable module name used by the host and the registry.
const Name = "license"

// Module is the built-in license module.
type Module struct{}

// New returns the license module.
func New() *Module {
	return &Module{}
}

// Manifest describes the license module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/system/licenses"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http"},
		Provides:    []string{"license"},
	}
}

// Start registers the embedded license inventory provider.
func (Module) Start(context.Context) error {
	return licensestore.Enable(storage.DefaultBroker())
}

// Stop unregisters the provider.
func (Module) Stop(context.Context) error {
	licensestore.Disable()
	return nil
}

// Mount registers the license routes on the controller-local group.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Local != nil {
		InitRouter(points.Local)
	}
}
