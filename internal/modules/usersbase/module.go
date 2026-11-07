// Package usersbase is the built-in users-base module. It owns local user
// management and everything that signs a local account in: password sign-in,
// sessions, 2FA, passkeys, recovery codes, API tokens and sign-in protection.
// External identity providers live in the users-ext module.
package usersbase

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	usersbasestore "github.com/0xJacky/Nginx-UI/internal/modules/usersbase/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/model"
)

// Name is the stable module name used by the host and the registry.
const Name = "users-base"

// Module is the built-in users-base module.
type Module struct{}

// New returns the users-base module.
func New() *Module {
	return &Module{}
}

// Manifest describes the users-base module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/users", "/profile"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Mandatory:   true,
		Permissions: []string{"http"},
		Provides:    []string{"auth"},
	}
}

// Start registers the local user storage provider.
func (Module) Start(context.Context) error {
	if model.UseDB() == nil {
		return nil
	}
	return usersbasestore.Initialize(model.UseDB(), storage.DefaultBroker())
}

// Stop unregisters the local user storage provider.
func (Module) Stop(context.Context) error {
	usersbasestore.Disable()
	return nil
}

// Mount registers the user routes on the three authorization levels: sign-in
// is public, account state is local, and user management is proxied.
func (Module) Mount(points coremodules.MountPoints) {
	InitAuthRouter(points.Public)
	InitTokenRouter(points.Local)
	InitUserRouter(points.Local)
	InitManageUserRouter(points.Proxy)
}
