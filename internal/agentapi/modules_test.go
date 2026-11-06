package agentapi

import "testing"

func baseManifest() ModuleManifest {
	return ModuleManifest{
		APIVersion: "action.v1", Runtime: "worker",
		Routes:       []ModuleRoute{{Method: "GET", Path: "demo"}},
		LegacyRoutes: []ModuleLegacyRoute{{Prefix: "/api/demo"}},
		Menu:         []ModuleMenu{{Path: "/demo", Title: "Demo"}},
		Settings:     []ModuleSetting{{Key: "a", Title: "A", Type: "string"}},
		Permissions:  []string{"http"},
		Features:     []string{"demo"},
		Dependencies: []string{"nginx-control"},
	}
}

func stateFromManifest(manifest ModuleManifest) ModuleState {
	return ModuleState{
		APIVersion: manifest.APIVersion, Runtime: manifest.Runtime,
		Routes: manifest.Routes, LegacyRoutes: manifest.LegacyRoutes,
		Menu: manifest.Menu, Settings: manifest.Settings,
		Permissions: manifest.Permissions, Features: manifest.Features,
		Dependencies: manifest.Dependencies,
	}
}

func TestSameContract(t *testing.T) {
	manifest := baseManifest()
	if !SameContract(stateFromManifest(manifest), manifest) {
		t.Fatal("matching contract reported different")
	}

	mutations := map[string]func(*ModuleManifest){
		"api version":   func(m *ModuleManifest) { m.APIVersion = "duplex.v1" },
		"runtime":       func(m *ModuleManifest) { m.Runtime = "action" },
		"routes":        func(m *ModuleManifest) { m.Routes = nil },
		"legacy routes": func(m *ModuleManifest) { m.LegacyRoutes = nil },
		"menu":          func(m *ModuleManifest) { m.Menu = nil },
		"settings":      func(m *ModuleManifest) { m.Settings[0].Type = "int" },
		"permissions":   func(m *ModuleManifest) { m.Permissions = []string{"secrets"} },
		"features":      func(m *ModuleManifest) { m.Features = nil },
		"dependencies":  func(m *ModuleManifest) { m.Dependencies = nil },
	}
	for name, mutate := range mutations {
		changed := baseManifest()
		mutate(&changed)
		state := stateFromManifest(baseManifest())
		if SameContract(state, changed) {
			t.Errorf("%s change was not detected", name)
		}
	}
}
