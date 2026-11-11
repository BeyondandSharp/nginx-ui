package plugins

import (
	"bytes"
	"context"
	"os"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestLocalModuleSpecsMatchCmd keeps the bundled module table in sync with the
// commands the build script produces.
func TestLocalModuleSpecsMatchCmd(t *testing.T) {
	entries, err := os.ReadDir("../../cmd")
	if err != nil {
		t.Fatal(err)
	}
	built := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "nginx-") {
			built[entry.Name()] = true
		}
	}
	remoteOnly := map[string]bool{
		"nginx-agent-upgrade-module": true,
		"nginx-backup-node-module":   true,
		// The node-db module is a node-side action binary: it is not bundled by
		// the controller build and reads its node key from the environment the
		// node provides, so it has no entry in localModuleSpecs yet.
		"nginx-nodedb-module": true,
	}
	seen := make(map[string]bool)
	for _, spec := range localModuleSpecs {
		if seen[spec.Name] {
			t.Errorf("duplicate module name %q", spec.Name)
		}
		seen[spec.Name] = true
		if !built[spec.Artifact] {
			t.Errorf("module %q references missing command cmd/%s", spec.Name, spec.Artifact)
		}
		if spec.Entry == "" || spec.APIVersion == "" {
			t.Errorf("module %q has an incomplete manifest", spec.Name)
		}
	}
	expected := len(built)
	for name := range remoteOnly {
		if built[name] {
			expected--
		}
	}
	if len(localModuleSpecs) != expected {
		t.Errorf("module table has %d entries, cmd has %d local nginx-* commands", len(localModuleSpecs), expected)
	}
}

// TestCertStoreNodeLocalModuleSpec keeps the certificate node module in the
// local module table so the local full core hosts it like every other node does.
func TestCertStoreNodeLocalModuleSpec(t *testing.T) {
	spec, ok := localModuleSpecByName("cert-store-node")
	if !ok {
		t.Fatal("cert-store-node is missing from the local module table")
	}
	if spec.Artifact != "nginx-cert-store-node-module" || spec.Entry != "nginx-cert-store-node-module" {
		t.Fatalf("unexpected artifact %q / entry %q", spec.Artifact, spec.Entry)
	}
	if spec.Runtime != "worker" {
		t.Fatalf("runtime = %q, want worker", spec.Runtime)
	}
	if len(spec.Permissions) != 1 || spec.Permissions[0] != "action" {
		t.Fatalf("permissions = %v, want [action]", spec.Permissions)
	}
	if len(spec.Provides) != 1 || spec.Provides[0] != "certificates" {
		t.Fatalf("provides = %v, want [certificates]", spec.Provides)
	}
}

func TestEnsureLocalModuleInstallsBundledArtifact(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	root := t.TempDir()
	modulesRoot := filepath.Join(root, "modules")
	artifactDir := filepath.Join(modulesRoot, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nwhile read line; do printf '%s\\n' '{\"ok\":true,\"output\":\"ok\"}'; done\n"
	artifact := filepath.Join(artifactDir, "nginx-selfcheck-module")
	if err := os.WriteFile(artifact, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NGINX_UI_MODULES_DIR", modulesRoot)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(root, "plugins"))

	ctx := context.Background()
	if err := ensureLocalModule(ctx, "selfcheck-node"); err != nil {
		t.Fatal(err)
	}
	h, err := getHost()
	if err != nil {
		t.Fatal(err)
	}
	state, ok := h.Status("selfcheck-node")
	if !ok || !state.Enabled || state.Version != localModuleVersion() {
		t.Fatalf("unexpected module state %+v", state)
	}
	if state.Env["NGINX_CONF_PATH"] == "" {
		t.Fatal("module environment is missing NGINX_CONF_PATH")
	}
	out, err := h.RunAction(ctx, "selfcheck-node", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"ok":true`) {
		t.Fatalf("unexpected module response %q", out)
	}
	// A second call must not reinstall.
	if err := ensureLocalModule(ctx, "selfcheck-node"); err != nil {
		t.Fatal(err)
	}
}

func TestRunLocalCollector(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	root := t.TempDir()
	modulesRoot := filepath.Join(root, "modules")
	artifactDir := filepath.Join(modulesRoot, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nwhile read line; do printf '%s\\n' '{\"ok\":true,\"snapshot\":{\"nginx\":{\"running\":true,\"pid\":1},\"stub_status\":{\"enabled\":true,\"raw\":\"Active connections: 2\"}}}'; done\n"
	artifact := filepath.Join(artifactDir, "nginx-performance-collector")
	if err := os.WriteFile(artifact, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NGINX_UI_MODULES_DIR", modulesRoot)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(root, "plugins"))

	snapshot, err := RunLocalCollector(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Nginx.Running || !snapshot.StubStatus.Enabled {
		t.Fatalf("unexpected snapshot %+v", snapshot)
	}
	if snapshot.CollectedAt.IsZero() {
		t.Fatal("collector timestamp is missing")
	}
}

func TestRunLocalTerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	root := t.TempDir()
	modulesRoot := filepath.Join(root, "modules")
	artifactDir := filepath.Join(modulesRoot, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nwhile read line; do printf 'out:%s\\n' \"$line\"; done\n"
	artifact := filepath.Join(artifactDir, "nginx-terminal-module")
	if err := os.WriteFile(artifact, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NGINX_UI_MODULES_DIR", modulesRoot)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(root, "plugins"))

	var stdout bytes.Buffer
	if err := RunLocalTerminal(context.Background(), strings.NewReader("hi\n"), &stdout); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "out:hi\n" {
		t.Fatalf("unexpected terminal output %q", stdout.String())
	}
}

func TestLocalModuleManifestCarriesContract(t *testing.T) {
	spec := localModuleSpec{
		Name: "demo", Entry: "demo", Artifact: "demo", APIVersion: "action.v1", Runtime: "worker",
		Features:     []string{"demo_feature"},
		Settings:     []agentapi.ModuleSetting{{Key: "k", Title: "K", Type: "string"}},
		Dependencies: []string{"selfcheck-node"},
		Permissions:  []string{"http"},
		Routes:       []agentapi.ModuleRoute{{Method: "GET", Path: "demo"}},
		LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/demo"}},
		Menu:         []agentapi.ModuleMenu{{Path: "/demo", Title: "Demo"}},
		Env:          func() map[string]string { return map[string]string{"DEMO": "1"} },
	}
	manifest := localModuleManifest(spec, "2.0.0", "abc")
	if manifest.Name != "demo" || manifest.Version != "2.0.0" || manifest.SHA256 != "abc" {
		t.Fatalf("unexpected identity %+v", manifest)
	}
	if manifest.Runtime != "worker" || len(manifest.Features) != 1 || len(manifest.Settings) != 1 {
		t.Fatalf("runtime contract lost: %+v", manifest)
	}
	if len(manifest.Permissions) != 1 || manifest.Permissions[0] != "http" {
		t.Fatalf("permissions lost: %+v", manifest.Permissions)
	}
	if len(manifest.Dependencies) != 1 || len(manifest.Routes) != 1 ||
		len(manifest.LegacyRoutes) != 1 || len(manifest.Menu) != 1 {
		t.Fatalf("module contract lost: %+v", manifest)
	}
	if manifest.Env["DEMO"] != "1" {
		t.Fatalf("environment lost: %+v", manifest.Env)
	}
}
