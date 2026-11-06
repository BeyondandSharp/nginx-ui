package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBundledModulesReportsAvailability(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	root := t.TempDir()
	modulesRoot := filepath.Join(root, "modules")
	artifactDir := filepath.Join(modulesRoot, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "nginx-apply-module"), []byte("artifact"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NGINX_UI_MODULES_DIR", modulesRoot)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(root, "plugins"))

	modules := BundledModules()
	if len(modules) != len(localModuleSpecs) {
		t.Fatalf("expected %d bundled modules, got %d", len(localModuleSpecs), len(modules))
	}
	byName := make(map[string]BundledModule, len(modules))
	for _, module := range modules {
		byName[module.Name] = module
	}
	apply := byName["nginx-apply"]
	if !apply.Available || apply.Installed || apply.Size == 0 {
		t.Fatalf("unexpected apply module state %+v", apply)
	}
	if control := byName["nginx-control"]; control.Available {
		t.Fatalf("control module reported available without an artifact: %+v", control)
	}
}
