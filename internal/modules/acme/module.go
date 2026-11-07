// Package acme is the built-in acme module. It owns the ACME side of the
// certificate capability: account storage and registration, DNS credentials
// and providers, and certificate issuance including renewal entry points. The
// certificate store itself belongs to cert-store.
package acme

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
)

// Name is the stable module name used by the host and the registry.
const Name = "acme"

// Module is the built-in acme module.
type Module struct{}

// New returns the acme module.
func New() *Module {
	return &Module{}
}

// Manifest describes the acme module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http"},
		Provides:    []string{"acme"},
		// The account and issuance records live in the certificate store, so
		// removing it without also removing acme would leave a broken module.
		Dependencies: []string{certstore.Name},
		// Issuance needs the certificate record interface, a DNS provider for
		// DNS-01 and the settings interface at run time.
		Capabilities:     []string{"certificates", "dns", "settings"},
		CapabilityScopes: map[string]string{"certificates": "local", "dns": "local", "settings": "local"},
	}
}

// Mount registers the ACME API and issuance WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
	}
	if points.WebSocket != nil {
		InitIssuanceWebSocketRouter(points.WebSocket)
	}
}
