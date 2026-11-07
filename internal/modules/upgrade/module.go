// Package upgrademodule is the built-in upgrade module. It owns release
// discovery, the upgrade channel and the WebSocket upgrade stream.
package upgrademodule

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
)

// Name is the stable module name used by the host and the registry.
const Name = "upgrade"

// Module is the built-in upgrade module.
type Module struct{}

// New returns the upgrade module.
func New() *Module {
	return &Module{}
}

// Manifest describes the upgrade module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/system/upgrade"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http"},
		Provides:    []string{"upgrade"},
	}
}

// Mount registers the release and channel routes plus the upgrade WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		points.Proxy.GET("upgrade/release", GetRelease)
		points.Proxy.GET("upgrade/current", GetCurrentVersion)
		points.Proxy.GET("upgrade/channel", GetUpgradeChannel)
		points.Proxy.POST("upgrade/channel", SaveUpgradeChannel)
	}
	if points.WebSocket != nil {
		points.WebSocket.GET("upgrade/perform", middleware.RequireSecureSession(), middleware.RejectInDemo(), PerformCoreUpgrade)
	}
}
