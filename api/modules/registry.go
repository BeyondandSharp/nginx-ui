package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

type registryEntry struct {
	Scope        string                       `json:"scope"`
	Installed    bool                         `json:"installed"`
	Available    bool                         `json:"available"`
	Name         string                       `json:"name"`
	Version      string                       `json:"version,omitempty"`
	Description  string                       `json:"description,omitempty"`
	Enabled      bool                         `json:"enabled"`
	Active       bool                         `json:"active"`
	Kind         string                       `json:"kind,omitempty"`
	Runtime      string                       `json:"runtime,omitempty"`
	Builtin      bool                         `json:"builtin,omitempty"`
	Mandatory    bool                         `json:"mandatory,omitempty"`
	Features     []string                     `json:"features,omitempty"`
	Settings     []agentapi.ModuleSetting     `json:"settings,omitempty"`
	Permissions  []string                     `json:"permissions,omitempty"`
	Size         int64                        `json:"size,omitempty"`
	Health       string                       `json:"health,omitempty"`
	Dependencies []string                     `json:"dependencies,omitempty"`
	Provides     []string                     `json:"provides,omitempty"`
	Capabilities []string                     `json:"capabilities,omitempty"`
	Pages        []string                     `json:"pages,omitempty"`
	Routes       []agentapi.ModuleRoute       `json:"routes,omitempty"`
	LegacyRoutes []agentapi.ModuleLegacyRoute `json:"legacy_routes,omitempty"`
	Menu         []agentapi.ModuleMenu        `json:"menu,omitempty"`
}

// Registry returns the modules of the selected node in one shape, including
// the bundled modules a local core has not installed yet.
func Registry(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	entries := make([]registryEntry, 0, len(modules))
	installedLocal := make(map[string]bool)
	for _, module := range modules {
		if module.Scope == "local" {
			installedLocal[module.Name] = true
		}
		entries = append(entries, registryEntry{
			Scope: module.Scope, Installed: module.Installed, Available: true,
			Name: module.Name, Version: module.Version, Description: module.Description,
			Enabled: module.Enabled, Active: module.Active,
			Kind: module.Kind, Runtime: module.Runtime, Builtin: module.Builtin,
			Mandatory: module.Mandatory, Features: module.Features,
			Settings: module.Settings, Permissions: module.Permissions, Size: module.Size,
			Health: module.Health, Dependencies: module.Dependencies,
			Provides: module.Provides, Capabilities: module.Capabilities,
			Pages: module.Pages, Routes: module.Routes,
			LegacyRoutes: module.LegacyRoutes, Menu: module.Menu,
		})
	}
	if !nodemodule.IsRemote(node) {
		for _, bundled := range plugins.BundledModules() {
			if installedLocal[bundled.Name] {
				continue
			}
			entries = append(entries, registryEntry{
				Scope: "local", Installed: false, Available: bundled.Available,
				Name: bundled.Name, Version: bundled.Version, Features: bundled.Features,
				Settings: bundled.Settings, Size: bundled.Size,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"modules": entries})
}
