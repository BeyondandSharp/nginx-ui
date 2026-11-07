// Package nginxmanagement is the built-in nginx-management module. It owns the
// management surface of nginx: sites, streams, snippets, access control,
// configuration, templates, upstreams and ingress. The nginx basic functions
// (test, reload, restart) stay in the core, so an operator can always control
// nginx even when this module is uninstalled.
package nginxmanagement

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	accesslist "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/access_list"
	configapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/config"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/ingress"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/pages"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/sites"
	snippetapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/snippet"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/streams"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/template"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/upstream"
)

// Name is the stable module name used by the host and the registry.
const Name = "nginx-management"

// Module is the built-in nginx-management module.
type Module struct{}

// New returns the nginx-management module.
func New() *Module {
	return &Module{}
}

// Manifest describes the nginx-management module to the host.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:             Name,
		Pages:            []string{"/sites", "/snippets", "/streams", "/access-lists", "/config", "/upstream", "/ingresses"},
		Version:          "1.0.0",
		APIVersion:       "builtin.v1",
		Runtime:          "builtin",
		Builtin:          true,
		Permissions:      []string{"http"},
		Capabilities:     []string{"files", "settings"},
		CapabilityScopes: map[string]string{"files": "node", "settings": "local"},
	}
}

// Mount registers the management routes. Nginx basic control is not here: the
// core keeps it so a node without this module can still test and reload.
func (Module) Mount(points coremodules.MountPoints) {
	if points.Proxy != nil {
		sites.InitRouter(points.Proxy)
		streams.InitRouter(points.Proxy)
		snippetapi.InitRouter(points.Proxy)
		accesslist.InitRouter(points.Proxy)
		configapi.InitRouter(points.Proxy)
		template.InitRouter(points.Proxy)
		upstream.InitHTTPRouter(points.Proxy)
		ingress.InitRouter(points.Proxy)
	}
	if points.WebSocket != nil {
		sites.InitWebSocketRouter(points.WebSocket)
		upstream.InitWebSocketRouter(points.WebSocket)
	}
	if points.Root != nil {
		pages.InitRouter(points.Root)
	}
}
