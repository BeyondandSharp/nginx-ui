// Package logstore is the built-in log store module. It owns the log-store
// capability, and the parser, indexer and searcher service lives in its
// nginxlog subpackage. The module starts and stops that service through the
// host lifecycle, and the kernel start at boot is gated by the persisted
// module state.
package logstore

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	nginxlog "github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
)

// Name is the stable module name used by the host and the registry.
const Name = "log-store"

// Module is the built-in log store module.
type Module struct{}

// New returns the log store module.
func New() *Module {
	return &Module{}
}

// Manifest describes the log store module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:         Name,
		Version:      "1.0.0",
		APIVersion:   "builtin.v1",
		Runtime:      "builtin",
		Builtin:      true,
		Permissions:  []string{"http"},
		Provides:     []string{"logs"},
		Capabilities: []string{"files", "settings"},
	}
}

// Start initializes the log indexer, searcher and analytics services.
func (Module) Start(ctx context.Context) error {
	nginxlog.InitializeServices(ctx)
	return nil
}

// Stop tears the log services down when the module is disabled or removed.
func (Module) Stop(context.Context) error {
	nginxlog.StopServices()
	return nil
}
