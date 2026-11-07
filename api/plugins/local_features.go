package plugins

import "slices"

// LocalFeatureState returns feature availability for controller-local modules.
// Features without an installed local module remain caller-controlled so the
// controller's built-in pages keep their existing availability.
func LocalFeatureState() map[string]bool {
	state := map[string]bool{}
	h, err := getHost()
	if err != nil {
		return state
	}
	for _, module := range h.List() {
		features := module.Features
		if len(features) == 0 {
			features = localModuleFeatureList(module.Name)
		}
		for _, feature := range features {
			state[feature] = module.Enabled
		}
	}
	return state
}

// LocalUIFeatureState returns the feature flags of local modules that render
// their user-facing part in this SPA. A module opts in with the ui permission,
// so a display module keeps gating its page while a remote node is selected.
func LocalUIFeatureState() map[string]bool {
	state := map[string]bool{}
	h, err := getHost()
	if err != nil {
		return state
	}
	for _, module := range h.List() {
		if !declaresUI(module.Permissions) {
			continue
		}
		for _, feature := range module.Features {
			state[feature] = module.Enabled
		}
	}
	return state
}

// declaresUI reports whether the permission list explicitly grants the ui
// permission. An empty list keeps legacy access for operations, but it must
// not turn a data module into a UI module.
func declaresUI(permissions []string) bool {
	for _, permission := range permissions {
		if permission == "ui" || permission == "*" {
			return true
		}
	}
	return false
}

// LocalPage is one frontend page a local module owns.
type LocalPage struct {
	Path    string
	Module  string
	Enabled bool
}

// LocalPages returns the frontend pages owned by local modules, including
// disabled modules, so the frontend can gate a page on module availability
// without keeping its own route map.
func LocalPages() []LocalPage {
	h, err := getHost()
	if err != nil {
		return nil
	}
	pages := make([]LocalPage, 0)
	for _, module := range h.List() {
		for _, path := range module.Pages {
			pages = append(pages, LocalPage{
				Path:    path,
				Module:  module.Name,
				Enabled: module.Installed && module.Enabled && module.Active,
			})
		}
	}
	slices.SortFunc(pages, func(left, right LocalPage) int {
		if left.Path != right.Path {
			if left.Path < right.Path {
				return -1
			}
			return 1
		}
		if left.Module < right.Module {
			return -1
		}
		if left.Module > right.Module {
			return 1
		}
		return 0
	})
	return pages
}

// LocalCapabilityStates reports which capabilities a healthy local module
// provides.
func LocalCapabilityStates() map[string]bool {
	states := make(map[string]bool)
	h, err := getHost()
	if err != nil {
		return states
	}
	for _, module := range h.List() {
		if !module.Installed || !module.Enabled || !module.Active {
			continue
		}
		if module.Health != "" && module.Health != "healthy" {
			continue
		}
		for _, capability := range module.Provides {
			states[capability] = true
		}
	}
	return states
}

// LocalModuleRequirement is the runtime capability contract of one module.
type LocalModuleRequirement struct {
	Capabilities []string
	Scopes       map[string]string
}

// LocalModuleRequirements returns the runtime capabilities each module needs
// and where each one must be satisfied ("local" or "node"; empty means either).
func LocalModuleRequirements() map[string]LocalModuleRequirement {
	requirements := make(map[string]LocalModuleRequirement)
	h, err := getHost()
	if err != nil {
		return requirements
	}
	for _, module := range h.List() {
		if len(module.Capabilities) == 0 {
			continue
		}
		requirements[module.Name] = LocalModuleRequirement{
			Capabilities: module.Capabilities,
			Scopes:       module.CapabilityScopes,
		}
	}
	return requirements
}
