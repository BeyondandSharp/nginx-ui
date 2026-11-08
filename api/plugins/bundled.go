package plugins

import (
	"os"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"path/filepath"
	"runtime"
)

// BundledModule describes one module shipped with the core. A node lists the
// bundled set even when an artifact is missing so the module manager can show
// what the distribution provides.
type BundledModule struct {
	Name      string                   `json:"name"`
	Version   string                   `json:"version"`
	Entry     string                   `json:"entry"`
	Artifact  string                   `json:"artifact"`
	Features  []string                 `json:"features,omitempty"`
	Pages     []string                 `json:"pages,omitempty"`
	Settings  []agentapi.ModuleSetting `json:"settings,omitempty"`
	Installed bool                     `json:"installed"`
	Enabled   bool                     `json:"enabled"`
	Available bool                     `json:"available"`
	Health    string                   `json:"health,omitempty"`
	Size      int64                    `json:"size,omitempty"`
}

// BundledModules returns the bundled module set annotated with install state.
func BundledModules() []BundledModule {
	version := localModuleVersion()
	host, _ := getHost()
	modules := make([]BundledModule, 0, len(localModuleSpecs))
	for _, spec := range localModuleSpecs {
		item := BundledModule{
			Name: spec.Name, Version: version, Entry: spec.Entry,
			Artifact: spec.Artifact, Features: spec.Features, Settings: spec.Settings,
		}
		artifactPath := filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, spec.Artifact)
		if info, err := os.Stat(artifactPath); err == nil && !info.IsDir() {
			item.Available = true
			item.Size = info.Size()
		}
		if host != nil {
			if state, ok := host.Status(spec.Name); ok {
				item.Installed = true
				item.Enabled = state.Enabled
				item.Health = state.Health
				if state.Version != "" {
					item.Version = state.Version
				}
			}
		}
		modules = append(modules, item)
	}
	return modules
}
