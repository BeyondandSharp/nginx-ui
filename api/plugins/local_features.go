package plugins

var localModuleFeatures = map[string][]string{
	"nginx-selfcheck": {"selfcheck"},
	"nginx-control":   {"nginx_control"},
}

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
			features = localModuleFeatures[module.Name]
		}
		for _, feature := range features {
			state[feature] = module.Enabled
		}
	}
	return state
}
