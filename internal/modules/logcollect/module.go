// Package logcollect is the built-in log collection module. It owns the
// periodic incremental indexing job and runs on top of the log store.
package logcollect

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// Name is the stable module name used by the host and the registry.
const Name = "log-collect"

// Module is the built-in log collection module.
type Module struct{}

// New returns the log collection module.
func New() *Module {
	return &Module{}
}

// Manifest describes the log collection module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http"},
		// Collection has no meaning without the store.
		Dependencies: []string{"log-store"},
	}
}
