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

// registryEntryFrom maps one module to the registry shape. Availability keeps
// a missing artifact distinguishable from an installed module so the manager
// can disable its install action.
func registryEntryFrom(module nodemodule.Module) registryEntry {
	return registryEntry{
		Scope: module.Scope, Installed: module.Installed,
		// A builtin that is currently uninstalled can still be installed from
		// the distribution; an artifact module is available when its file is.
		Available: module.Installed || module.Builtin || module.Size > 0,
		Name:      module.Name, Version: module.Version, Description: module.Description,
		Enabled: module.Enabled, Active: module.Active,
		Kind: module.Kind, Runtime: module.Runtime, Builtin: module.Builtin,
		Mandatory: module.Mandatory, Features: module.Features,
		Settings: module.Settings, Permissions: module.Permissions, Size: module.Size,
		Health: module.Health, Dependencies: module.Dependencies,
		Provides: module.Provides, Capabilities: module.Capabilities,
		Pages: module.Pages, Routes: module.Routes,
		LegacyRoutes: module.LegacyRoutes, Menu: module.Menu,
	}
}

// Registry returns this controller's modules and, when a node is selected, the
// modules of that node in the same shape. The module manager is one tree: local
// modules keep their pages and actions while node modules are labelled with
// their scope. Bundled modules a local core has not installed yet are included
// so they can be installed from the same list.
func Registry(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	localModules, err := nodemodule.List(c.Request.Context(), nil, nil)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	entries := make([]registryEntry, 0, len(localModules))
	installedLocal := make(map[string]bool, len(localModules))
	for _, module := range localModules {
		if module.Scope == "local" {
			installedLocal[module.Name] = true
		}
		entries = append(entries, registryEntryFrom(module))
	}
	if node != nil {
		nodeModules, listErr := nodemodule.List(c.Request.Context(), node, client)
		if listErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": listErr.Error()})
			return
		}
		for _, module := range nodeModules {
			entries = append(entries, registryEntryFrom(module))
		}
	}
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
	// Controller artifacts are removable now, so an uninstalled artifact must
	// stay in the catalog like a bundled node module: the manager can install
	// it again from the bundled modules directory.
	for _, bundled := range plugins.ControllerArtifactModules() {
		if installedLocal[bundled.Name] {
			continue
		}
		entries = append(entries, registryEntry{
			Scope: "local", Installed: false, Available: bundled.Available,
			Name: bundled.Name, Version: bundled.Version, Features: bundled.Features,
			Pages: bundled.Pages, Size: bundled.Size,
		})
	}
	c.JSON(http.StatusOK, gin.H{"modules": entries})
}
