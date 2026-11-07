// Package notify is the built-in notify module. It owns notifications and
// external notifications: the in-app notification API and the external
// delivery channels. Delivery services stay in the core for now.
package notify

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	externalnotify "github.com/0xJacky/Nginx-UI/internal/modules/notify/externalnotify"
	"github.com/0xJacky/Nginx-UI/internal/modules/notify/notification"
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
		Permissions: []string{"http"},
		Provides:    []string{"notify"},
	}
}

// Mount registers the notification and external notification routes.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy == nil {
		return
	}
	notification.InitRouter(points.Proxy)
	externalnotify.InitRouter(points.Proxy)
}
