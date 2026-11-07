// Package geoip is the built-in geoip module. It owns the GeoIP database
// status and download endpoints; the database reader itself stays in the core
// for the log analytics pipeline.
package geoip

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Name is the stable module name used by the host and the registry.
const Name = "geoip"

// Module is the built-in geoip module.
type Module struct{}

// New returns the geoip module.
func New() *Module {
	return &Module{}
}

// Manifest describes the geoip module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http"},
		Provides:    []string{"geoip"},
	}
}

// Mount registers the status endpoint on the proxy group and the download
// progress stream on the WebSocket group.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		points.Proxy.GET("/geolite/status", GetStatus)
	}
	if points.WebSocket != nil {
		points.WebSocket.GET("/geolite/download", DownloadGeoLiteDB)
	}
}
