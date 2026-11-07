package modules

import (
	"net/http"
	"slices"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// NavigationMenu is one page contributed by a module.
type NavigationMenu struct {
	Module string `json:"module"`
	Path   string `json:"path"`
	Title  string `json:"title"`
	Icon   string `json:"icon,omitempty"`
}

// NavigationPage is one frontend page owned by a local module. The frontend
// gates the page on Enabled instead of keeping a feature-to-route map.
type NavigationPage struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
	// MissingCapabilities lists declared capability dependencies with no
	// provider on this core or the selected node. The page stays reachable;
	// the frontend reports the capability as unavailable.
	MissingCapabilities []string `json:"missing_capabilities,omitempty"`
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
		"pages":             navigationPages(c),
		"unsupported_pages": navigationUnsupportedPages(c),
	})
}

func navigationNodeKind(c *gin.Context) string {
	if nodecontext.IsRuntime(c) {
		return "runtime"
	}
	return "full"
}

// navigationPages returns the pages owned by this core's modules. The page is
// rendered by the controller even when a remote node is selected, so the page
// list does not depend on the selected node; capability resolution does.
func navigationPages(c *gin.Context) []NavigationPage {
	localPages := plugins.LocalPages()
	requirements := plugins.LocalModuleCapabilities()
	localStates := plugins.LocalCapabilityStates()
	nodeStates := map[string]nodemodule.CapabilityState{}
	if nodecontext.IsRuntime(c) {
		if node, client, err := nodemodule.Target(c); err == nil {
			if resolved, resolveErr := nodemodule.Capabilities(c.Request.Context(), node, client); resolveErr == nil {
				nodeStates = resolved
			}
		}
	}
	pages := make([]NavigationPage, 0, len(localPages))
	for _, page := range localPages {
		pages = append(pages, NavigationPage{
			Path:                page.Path,
			Module:              page.Module,
			Enabled:             page.Enabled,
			MissingCapabilities: missingCapabilities(requirements[page.Module], localStates, nodeStates),
		})
	}
	return pages
}

// missingCapabilities returns the requirements without a local or selected-node
// provider. The core's in-process fallbacks are not module providers; a missing
// entry is reported to the user instead of hiding the page.
func missingCapabilities(required []string, local map[string]bool, node map[string]nodemodule.CapabilityState) []string {
	missing := make([]string, 0)
	for _, capability := range required {
		if local[capability] {
			continue
		}
		if state, ok := node[capability]; ok && state.Available {
			continue
		}
		missing = append(missing, capability)
	}
	slices.Sort(missing)
	return missing
}

func navigationUnsupportedPages(c *gin.Context) []string {
	if nodecontext.IsRuntime(c) {
		return runtimeUnsupportedPages
	}
	return []string{}
}

func navigationMenus(c *gin.Context) []NavigationMenu {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nil
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		return nil
	}
	menus := make([]NavigationMenu, 0)
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		for _, item := range module.Menu {
			menus = append(menus, NavigationMenu{
				Module: module.Name, Path: item.Path, Title: item.Title, Icon: item.Icon,
			})
		}
	}
	return menus
}
