// Package dnsmodule is the built-in dns module. It owns DNS domain and record
// management, DDNS configuration and the ACME DNS challenge endpoints. Provider
// integrations stay in the core.
package dnsmodule

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/model"
)

// Name is the stable module name used by the host and the registry.
const Name = "dns"

// Module is the built-in dns module.
type Module struct{}

// New returns the dns module.
func New() *Module {
	return &Module{}
}

// Manifest describes the dns module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/dns"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http", "ui", "secrets"},
		Features:         []string{"dns"},
		Provides:         []string{"dns"},
		Capabilities:     []string{"settings"},
		CapabilityScopes: map[string]string{"settings": "local"},
	}
}

// Start registers the DNS domain storage provider.
func (Module) Start(context.Context) error {
	if model.UseDB() == nil {
		return nil
	}
	return dnsstore.Initialize(model.UseDB(), storage.DefaultBroker())
}

// Stop unregisters the DNS domain storage provider.
func (Module) Stop(context.Context) error {
	dnsstore.Disable()
	return nil
}

// Mount registers record, DDNS and challenge routes on the proxy group.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy == nil {
		return
	}
	InitRouter(points.Proxy)
	InitChallengeRouter(points.Proxy)
}
