// Package logstore is the built-in log store module. It owns the log-store
// capability and will own the index service; the indexer implementation still
// lives in internal/nginx_log while the service split continues.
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
