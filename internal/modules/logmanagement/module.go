// Package logmanagement is the built-in log-management page module. It owns the
// /nginx_log page, the public geo boundary download and the log streaming
// WebSocket. The HTTP API and the indexer, searcher and analytics service moved
// into the log-store daemon artifact, so this module no longer mounts the HTTP
// routes: router/routers.go registers them explicitly and dispatches them to the
// artifact (or to the core handler for a runtime node).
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
		// The management surface needs a log interface at run time, provided by
		// the log-store daemon artifact (local) or by a remote node. It stays a
		// soft capability: the page remains usable without a provider.
		Capabilities: []string{"logs"},
	}
}

// Mount registers the public geo boundary route and the log streaming
// WebSocket. Both stay core-owned: the boundary route is an unauthenticated
// static map download, and the WebSocket tails files through the core nginx file
// access layer (including the runtime-agent bridge). Neither needs the
// in-process log service.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Public != nil {
		nginxlog.InitPublicRouter(points.Public)
	}
	if points.WebSocket != nil {
		nginxlog.InitWebSocketRouter(points.WebSocket)
	}
}
