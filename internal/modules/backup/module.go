// Package backupmodule is the built-in backup module. It owns backup,
// restore and auto-backup endpoints. The backup service and archive format
// stay in the core.
package backupmodule

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/model"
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
		Permissions:      []string{"http", "secrets"},
		Provides:         []string{"backup"},
		Capabilities:     []string{"files"},
		CapabilityScopes: map[string]string{"files": "local"},
	}
}

// Start registers the auto-backup storage provider while the module is enabled.
func (Module) Start(context.Context) error {
	if model.UseDB() == nil {
		return nil
	}
	return backupstore.Initialize(model.UseDB(), storage.DefaultBroker())
}

// Stop unregisters the auto-backup storage provider.
func (Module) Stop(context.Context) error {
	backupstore.Disable()
	return nil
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
