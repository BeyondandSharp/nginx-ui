package plugins

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// LocalModuleSettings returns the settings schema and effective values of a
// module hosted by this core.
func LocalModuleSettings(name string) ([]agentapi.ModuleSetting, map[string]string, bool) {
	h, err := getHost()
	if err != nil {
		return nil, nil, false
	}
	return h.ModuleSettings(name)
}

// SaveLocalModuleSettings validates and persists module settings.
func SaveLocalModuleSettings(name string, values map[string]string) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	return h.SetModuleSettings(name, values)
}
