// Package selfcheckmodule is the built-in selfcheck module. It owns the
// self-check API and page feature. A node runs the selfcheck-node task set;
// the in-process checks remain the fallback for source builds.
package selfcheckmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
)

// Name is the stable module name used by the host and the registry.
const Name = "selfcheck"

// Module is the built-in selfcheck module.
type Module struct{}

// New returns the selfcheck module.
func New() *Module {
	return &Module{}
}

// Manifest describes the selfcheck module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/system/self_check"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http", "websocket", "ui"},
		Features:         []string{"selfcheck"},
		Provides:         []string{"selfcheck"},
		Capabilities:     []string{"settings"},
		CapabilityScopes: map[string]string{"settings": "local"},
	}
}

// Mount registers the self-check API, its setup-time variant and the probe
// WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		points.Proxy.GET("self_check", SelfCheck)
		points.Proxy.POST("self_check/:name/fix", middleware.RequireSecureSession(), SelfCheckFix)
		points.Proxy.GET("self_check/timeout", TimeoutCheck)
	}
	if points.WebSocket != nil {
		points.WebSocket.GET("self_check/websocket", CheckWebSocket)
	}
	if points.Setup != nil {
		// The setup group reaches the same handlers before the instance is
		// configured; it keeps the proxy middleware the original registration
		// applied.
		group := points.Setup.Group("self_check", middleware.Proxy())
		group.GET("", SelfCheck)
		group.POST("/:name/fix", SelfCheckFix)
		group.GET("timeout", TimeoutCheck)
		points.Setup.GET("self_check/websocket", middleware.ProxyWs(), CheckWebSocket)
	}
}
