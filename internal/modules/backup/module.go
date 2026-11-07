// Package backupmodule is the built-in backup module. It owns backup,
// restore and auto-backup endpoints. The backup service and archive format
// stay in the core.
package backupmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host and the registry.
const Name = "backup"

// Module is the built-in backup module.
type Module struct{}

// New returns the backup module.
func New() *Module {
	return &Module{}
}

// Manifest describes the backup module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/backup"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http"},
		Provides:         []string{"backup"},
		Capabilities:     []string{"files"},
		CapabilityScopes: map[string]string{"files": "local"},
	}
}

// Mount registers the backup, restore and auto-backup routes. Restore also has
// a setup-time entry point because it is used during first-run import.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Local != nil {
		InitRouter(points.Local)
	}
	if points.Setup != nil {
		InitSetupRouter(points.Setup)
	}
	if points.Proxy != nil {
		InitAutoBackupRouter(points.Proxy)
	}
}
