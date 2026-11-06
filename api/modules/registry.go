package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

type registryEntry struct {
	Scope        string   `json:"scope"`
	Installed    bool     `json:"installed"`
	Available    bool     `json:"available"`
	Name         string   `json:"name"`
	Version      string   `json:"version,omitempty"`
	Description  string   `json:"description,omitempty"`
	Enabled      bool     `json:"enabled"`
	Active       bool     `json:"active"`
	Kind         string   `json:"kind,omitempty"`
	Runtime      string   `json:"runtime,omitempty"`
	Features     []string `json:"features,omitempty"`
	Permissions  []string `json:"permissions,omitempty"`
	Size         int64    `json:"size,omitempty"`
	Health       string   `json:"health,omitempty"`
	Dependencies []string `json:"dependencies,omitempty"`
}

// Registry returns controller-local plugins and, when a runtime node is
// selected, that node's modules in one shape.
func Registry(c *gin.Context) {
	entries := make([]registryEntry, 0)
	installedLocal := make(map[string]bool)
	for _, plugin := range plugins.LocalModuleRegistry() {
		installedLocal[plugin.Name] = true
		entries = append(entries, registryEntry{
			Scope: "local", Installed: true, Available: true,
			Name: plugin.Name, Version: plugin.Version,
			Description: plugin.Description, Enabled: plugin.Enabled, Active: plugin.Active,
			Kind: plugin.Kind, Runtime: plugin.Runtime, Features: plugin.Features, Permissions: plugin.Permissions,
			Size: plugin.Size, Health: plugin.Health, Dependencies: plugin.Dependencies,
		})
	}
	// Show the bundled modules a local node has not installed yet so the
	// module manager can offer them.
	for _, bundled := range plugins.BundledModules() {
		if installedLocal[bundled.Name] {
			continue
		}
		entries = append(entries, registryEntry{
			Scope: "local", Installed: false, Available: bundled.Available,
			Name: bundled.Name, Version: bundled.Version, Features: bundled.Features,
			Size: bundled.Size,
		})
	}
	if nodecontext.IsRuntime(c) {
		_, client, ok := runtimeClient(c)
		if !ok {
			return
		}
		for _, module := range agentmodules.List(c.Request.Context(), client) {
			entries = append(entries, registryEntry{
				Scope: "node", Installed: module.Installed, Available: true,
				Name: module.Name, Version: module.Version,
				Description: module.Description, Enabled: module.Enabled, Active: module.Active,
				Kind: module.Kind, Runtime: module.Runtime, Features: module.Features, Permissions: module.Permissions,
				Size: module.Size, Health: module.Health, Dependencies: module.Dependencies,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"modules": entries})
}
