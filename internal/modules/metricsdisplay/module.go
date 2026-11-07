// Package metricsdisplay is the built-in metrics-display module. It owns the
// dashboard UI surface: its feature flag, the analytics API and the streaming
// analytics WebSocket. Collection is a separate module, so a display-only
// instance can render metrics from a reachable provider.
package metricsdisplay

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/analytic"
)

// Name is the stable module name used by the host and the registry.
const Name = "metrics-display"

// Module is the built-in metrics-display module.
type Module struct{}

// New returns the metrics-display module.
func New() *Module {
	return &Module{}
}

// Manifest describes the metrics-display module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/dashboard"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http", "ui"},
		Features:    []string{"dashboard"},
		// The display needs a metrics provider at run time, local or remote.
		// It is not a hard dependency: without a provider the page reports the
		// capability as disabled.
		Capabilities:     []string{"metrics"},
		CapabilityScopes: map[string]string{"metrics": "node"},
	}
}

// Mount registers the dashboard API and its analytics WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		analytic.InitRouter(points.Proxy)
	}
	if points.WebSocket != nil {
		analytic.InitWebSocketRouter(points.WebSocket)
	}
}
