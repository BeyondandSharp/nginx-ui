// Package notify is the built-in notify module. It owns notifications and
// external notifications: the in-app notification API and the external
// delivery channels. Delivery services stay in the core for now.
package notify

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	externalnotify "github.com/0xJacky/Nginx-UI/internal/modules/notify/externalnotify"
	"github.com/0xJacky/Nginx-UI/internal/modules/notify/notification"
	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/model"
)

// Name is the stable module name used by the host and the registry.
const Name = "notify"

// Module is the built-in notify module.
type Module struct{}

// New returns the notify module.
func New() *Module {
	return &Module{}
}

// Manifest describes the notify module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/notifications"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http", "secrets"},
		Provides:    []string{"notify"},
	}
}

// Start registers the notification storage provider while the module is
// enabled. The kernel bootstrap already does this on a fresh start; this keeps
// re-enable after a disable working.
func (Module) Start(context.Context) error {
	if model.UseDB() == nil {
		return nil
	}
	return notifystore.Enable(model.UseDB(), storage.DefaultBroker())
}

// Stop unregisters the provider; notification writes then report the storage as
// disabled instead of silently falling back to the table.
func (Module) Stop(context.Context) error {
	notifystore.Disable()
	return nil
}

// Mount registers the notification and external notification routes.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy == nil {
		return
	}
	notification.InitRouter(points.Proxy)
	externalnotify.InitRouter(points.Proxy)
}
