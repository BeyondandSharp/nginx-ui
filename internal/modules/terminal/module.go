// Package terminalmodule is the built-in terminal module. It owns the PTY
// endpoint and gates the terminal page. A node runs the terminal-node duplex
// executor; the in-process PTY remains the fallback for source builds.
package terminalmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host and the registry.
const Name = "terminal"

// Module is the built-in terminal module.
type Module struct{}

// New returns the terminal module.
func New() *Module {
	return &Module{}
}

// Manifest describes the terminal module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/terminal"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"websocket", "ui", "secrets"},
		Features:         []string{"terminal"},
		Provides:         []string{"terminal"},
		Capabilities:     []string{"auth"},
		CapabilityScopes: map[string]string{"auth": "local"},
	}
}

// Mount registers the PTY endpoint on the controller-local WebSocket group.
// The handler itself applies the interactive and secure-session gates before
// proxying to a child node.
func (Module) Mount(points coremodules.MountPoints) {
	if points.LocalWebSocket != nil {
		InitRouter(points.LocalWebSocket)
	}
}
