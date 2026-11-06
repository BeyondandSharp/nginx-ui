package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

// NavigationMenu is one page contributed by a module.
type NavigationMenu struct {
	Module string `json:"module"`
	Path   string `json:"path"`
	Title  string `json:"title"`
	Icon   string `json:"icon,omitempty"`
}

// runtimeUnsupportedPages are frontend page prefixes a runtime node cannot
// serve because they need the core's own database or host access.
var runtimeUnsupportedPages = []string{
	"preference", "backup", "notifications", "users", "ingresses", "nodes", "profile",
}

// Navigation returns everything the frontend needs to render the sidebar and
// guard routes for the selected node: the node kind, the resolved feature
// flags, the menus modules contribute and the pages this node cannot serve.
// The frontend must not keep its own copy of this knowledge.
func Navigation(c *gin.Context) {
	features, ok := featureMap(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"node_kind":         navigationNodeKind(c),
		"features":          features,
		"menus":             navigationMenus(c),
		"unsupported_pages": navigationUnsupportedPages(c),
	})
}

func navigationNodeKind(c *gin.Context) string {
	if nodecontext.IsRuntime(c) {
		return "runtime"
	}
	return "full"
}

func navigationUnsupportedPages(c *gin.Context) []string {
	if nodecontext.IsRuntime(c) {
		return runtimeUnsupportedPages
	}
	return []string{}
}

func navigationMenus(c *gin.Context) []NavigationMenu {
	menus := make([]NavigationMenu, 0)
	for _, plugin := range plugins.LocalModuleRegistry() {
		if !plugin.Enabled {
			continue
		}
		for _, item := range plugin.Menu {
			menus = append(menus, NavigationMenu{
				Module: plugin.Name, Path: item.Path, Title: item.Title, Icon: item.Icon,
			})
		}
	}
	if nodecontext.IsRuntime(c) {
		if _, client, ok := runtimeClient(c); ok {
			for _, module := range agentmodules.List(c.Request.Context(), client) {
				if !module.Enabled || !module.Active || module.Error != "" {
					continue
				}
				for _, item := range module.Menu {
					menus = append(menus, NavigationMenu{
						Module: module.Name, Path: item.Path, Title: item.Title, Icon: item.Icon,
					})
				}
			}
		}
	}
	return menus
}
