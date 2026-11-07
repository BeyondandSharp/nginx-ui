// Package aimodule is the built-in ai module. It owns the LLM surface:
// sessions, chat completions, model listing, title generation and the code
// completion WebSocket. MCP management is still core.
package aimodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	aimcp "github.com/0xJacky/Nginx-UI/internal/modules/ai/mcp"
)

// Name is the stable module name used by the host and the registry.
const Name = "ai"

// Module is the built-in ai module.
type Module struct{}

// New returns the ai module.
func New() *Module {
	return &Module{}
}

// Manifest describes the ai module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http", "websocket", "secrets"},
		Provides:         []string{"ai"},
		Capabilities:     []string{"settings"},
		CapabilityScopes: map[string]string{"settings": "local"},
	}
}

// Mount registers the proxied session routes, the controller-local LLM routes
// and the controller-local code completion WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
		aimcp.InitManagementRouter(points.Proxy)
	}
	if points.Local != nil {
		InitLocalRouter(points.Local)
	}
	if points.LocalWebSocket != nil {
		InitLocalWebSocketRouter(points.LocalWebSocket)
	}
	if points.Root != nil {
		aimcp.InitRouter(points.Root)
	}
}
