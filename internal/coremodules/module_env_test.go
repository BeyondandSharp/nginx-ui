package coremodules

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// TestModuleEnvExportsNodeDBRoot pins the environment the node modules need to
// resolve their per-node database: NGINX_UI_NODE_DB_ROOT is the module data
// root, so the node key supplied with each action becomes one subdirectory.
func TestModuleEnvExportsNodeDBRoot(t *testing.T) {
	root := t.TempDir()
	dataRoot := filepath.Join(root, "module-data")
	host, err := New(Config{
		Root:     filepath.Join(root, "modules"),
		DataRoot: dataRoot,
		Env:      []string{"NGINX_CONF_PATH=/etc/nginx/nginx.conf"},
	})
	if err != nil {
		t.Fatal(err)
	}

	env := host.moduleEnv(agentapi.ModuleManifest{Name: "nginx-management-node", Version: "1.0.0"})
	wantNodeDBRoot := "NGINX_UI_NODE_DB_ROOT=" + dataRoot
	wantConfPath := "NGINX_CONF_PATH=/etc/nginx/nginx.conf"
	gotNodeDBRoot, gotConfPath := false, false
	for _, entry := range env {
		if entry == wantNodeDBRoot {
			gotNodeDBRoot = true
		}
		if entry == wantConfPath {
			gotConfPath = true
		}
	}
	if !gotNodeDBRoot {
		t.Fatalf("module env has no %q: %s", wantNodeDBRoot, strings.Join(env, ", "))
	}
	if !gotConfPath {
		t.Fatalf("module env lost the host environment: %s", strings.Join(env, ", "))
	}
}
