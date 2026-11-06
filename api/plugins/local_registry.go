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
	Menu         []agentapi.ModuleMenu        `json:"menu,omitempty"`
	Settings     []agentapi.ModuleSetting     `json:"settings,omitempty"`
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
	for _, state := range h.List() {
		entries = append(entries, LocalModuleEntry{
			Name: state.Name, Version: state.Version,
			Enabled: state.Enabled, Active: state.Active,
			Kind: state.Kind, Runtime: state.Runtime,
			Features: state.Features, Permissions: state.Permissions, Size: 0, Routes: state.Routes,
			LegacyRoutes: state.LegacyRoutes,
			Menu:         state.Menu,
			Settings:     state.Settings,
			Health:       state.Health, Dependencies: state.Dependencies,
		})
	}
	return entries
}
