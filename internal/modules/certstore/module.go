// Package certstore is the built-in cert-store module. It owns the certificate
// store and basic management: import, export, revoke, archive, self-signed
// certificates and deployment. ACME account storage and issuance belong to the
// acme side.
package certstore

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	certstorestore "github.com/0xJacky/Nginx-UI/internal/modules/certstore/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/model"
)

// Name is the stable module name used by the host and the registry.
const Name = "cert-store"

// Module is the built-in cert-store module.
type Module struct{}

// New returns the cert-store module.
func New() *Module {
	return &Module{}
}

// Manifest describes the cert-store module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/certificates"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http", "ui", "secrets"},
		// The certificate page is rendered by this core, so the store owns the
		// feature flag.
		Features:         []string{"certificates"},
		Provides:         []string{"certificates"},
		Capabilities:     []string{"files"},
		CapabilityScopes: map[string]string{"files": "local"},
	}
}

// Start registers the certificate storage provider.
func (Module) Start(context.Context) error {
	if model.UseDB() == nil {
		return nil
	}
	return certstorestore.Initialize(model.UseDB(), storage.DefaultBroker())
}

// Stop unregisters the certificate storage provider.
func (Module) Stop(context.Context) error {
	certstorestore.Disable()
	return nil
}

// Mount registers the certificate routes and revocation WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
	}
	if points.WebSocket != nil {
		InitWebSocketRouter(points.WebSocket)
	}
}
