package plugins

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
