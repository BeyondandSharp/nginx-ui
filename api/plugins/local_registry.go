package plugins

import "github.com/0xJacky/Nginx-UI/internal/agentapi"

// LocalModuleEntry is the neutral controller-local module shape used by the
// unified module registry.
type LocalModuleEntry struct {
	Name         string                       `json:"name"`
	Version      string                       `json:"version"`
	Description  string                       `json:"description,omitempty"`
	Enabled      bool                         `json:"enabled"`
	Active       bool                         `json:"active"`
	Kind         string                       `json:"kind,omitempty"`
	Runtime      string                       `json:"runtime,omitempty"`
	Features     []string                     `json:"features,omitempty"`
	Permissions  []string                     `json:"permissions,omitempty"`
	Size         int64                        `json:"size,omitempty"`
	Routes       []agentapi.ModuleRoute       `json:"routes,omitempty"`
	LegacyRoutes []agentapi.ModuleLegacyRoute `json:"legacy_routes,omitempty"`
	Health       string                       `json:"health,omitempty"`
	Dependencies []string                     `json:"dependencies,omitempty"`
}

// LocalModuleRegistry returns controller-local plugins in the unified shape.
func LocalModuleRegistry() []LocalModuleEntry {
	h, err := getHost()
	if err != nil {
		return nil
	}
	entries := make([]LocalModuleEntry, 0)
	for _, plugin := range h.List() {
		entries = append(entries, LocalModuleEntry{
			Name: plugin.Manifest.Name, Version: plugin.Manifest.Version,
			Enabled: plugin.Enabled, Active: plugin.Enabled,
			Kind: plugin.Manifest.Kind, Runtime: plugin.Manifest.Runtime,
			Features: plugin.Manifest.Features, Permissions: plugin.Manifest.Permissions, Size: 0, Routes: plugin.Manifest.Routes,
			LegacyRoutes: plugin.Manifest.LegacyRoutes,
			Health:       h.Health(plugin.Manifest.Name), Dependencies: plugin.Manifest.Dependencies,
		})
	}
	return entries
}
