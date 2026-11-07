// Package nodesmodule is the built-in nodes module. It owns node and cluster
// management: pairing, node credentials, namespace sync and the enabled-node
// WebSocket. Node transport and credentials stay in the core.
package nodesmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host and the registry.
const Name = "nodes"

// Module is the built-in nodes module.
type Module struct{}

// New returns the nodes module.
func New() *Module {
	return &Module{}
}

// Manifest describes the nodes module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/nodes", "/namespaces"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http", "websocket", "secrets"},
		Provides:         []string{"nodes"},
		Capabilities:     []string{"files", "certificates"},
		CapabilityScopes: map[string]string{"files": "local", "certificates": "local"},
	}
}

// Mount registers node and namespace routes on the proxy group, reboot on the
// same group, and the enabled-node stream on the WebSocket group.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		InitRouter(points.Proxy)
		InitRebootRouter(points.Proxy)
	}
	if points.WebSocket != nil {
		InitWebSocketRouter(points.WebSocket)
	}
}
