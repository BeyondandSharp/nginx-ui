// Package logstore is the built-in log store module. It owns the log-store
// capability, and the parser, indexer and searcher service lives in its
// nginxlog subpackage. The kernel still starts that service; handing the
// lifecycle to the module is the remaining split.
package logstore

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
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
