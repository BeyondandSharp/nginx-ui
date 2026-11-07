// Package logmanagement is the built-in log-management module. It owns the
// log management API: the raw page, search, analytics, geo maps and index
// administration. Raw log reads on a node come from the log-display module,
// and the indexer itself is still part of the core.
package logmanagement

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	nginxlog "github.com/0xJacky/Nginx-UI/internal/modules/logmanagement/logapi"
)

// Name is the stable module name used by the host and the registry.
const Name = "log-management"

// Module is the built-in log-management module.
type Module struct{}

// New returns the log-management module.
func New() *Module {
	return &Module{}
}

// Manifest describes the log-management module to the host. It renders the log
// pages, so it declares the ui permission and gates the nginx_log feature.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:        Name,
		Pages:       []string{"/nginx_log"},
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"http", "ui"},
		Features:    []string{"nginx_log"},
		// The management surface needs a log interface at run time, local or
		// remote. The indexer stays in the core for now.
		Capabilities:     []string{"logs"},
		CapabilityScopes: map[string]string{"logs": "node"},
	}
}

// Mount registers the management routes, the public geo boundary route and
// the log streaming WebSocket.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		nginxlog.InitRouter(points.Proxy)
	}
	if points.Public != nil {
		nginxlog.InitPublicRouter(points.Public)
	}
	if points.WebSocket != nil {
		nginxlog.InitWebSocketRouter(points.WebSocket)
	}
}
