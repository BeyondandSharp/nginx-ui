package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/localmodules"
)

// RunLocalControl executes a controller-local Nginx control action.
func RunLocalControl(ctx context.Context, action string) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	name := "nginx-control"
	if _, err := h.Entry(name); err != nil {
		if err := installLocalModule(h, name, "control", "nginx-control-module", map[string]string{
			"NGINX_CONF_PATH": "/etc/nginx/nginx.conf",
			"NGINX_SBIN_PATH": "/usr/sbin/nginx",
		}); err != nil {
			return nil, err
		}
	}
	return h.InvokeAction(ctx, name, action, nil)
}

func installLocalModule(h *localmodules.Host, name, entry, artifactFile string, env map[string]string) error {
	root := os.Getenv("NGINX_UI_MODULES_DIR")
	if root == "" {
		root = "/etc/nginx-ui/modules"
	}
	path := filepath.Join(root, runtime.GOOS+"-"+runtime.GOARCH, artifactFile)
	artifact, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(artifact)
	sha := hex.EncodeToString(sum[:])
	workerRuntime := ""
	switch name {
	case "nginx-files", "nginx-control", "nginx-selfcheck", "nginx-apply":
		workerRuntime = "worker"
	}
	if existing, ok := h.Get(name); ok && existing.Manifest.SHA256 == sha && existing.Manifest.Runtime == workerRuntime {
		return nil
	}
	_, err = h.Install(agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256: sha, Env: env, Features: localModuleFeatures[name], Runtime: workerRuntime,
	}, artifact)
	return err
}
