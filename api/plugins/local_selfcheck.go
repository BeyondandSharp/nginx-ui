package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// RunLocalSelfCheck executes the controller-local self-check module. The
// controller is also a node, so it uses the same module contract as the agent.
func RunLocalSelfCheck(ctx context.Context) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	name := "nginx-selfcheck"
	if _, err := h.Executable(name); err != nil {
		if err := installLocalSelfCheck(ctx, h); err != nil {
			return nil, err
		}
	}
	return h.RunAction(ctx, name, "self_check.run", nil)
}

func installLocalSelfCheck(ctx context.Context, h *coremodules.Host) error {
	root := os.Getenv("NGINX_UI_MODULES_DIR")
	if root == "" {
		root = "/etc/nginx-ui/modules"
	}
	path := filepath.Join(root, runtime.GOOS+"-"+runtime.GOARCH, "nginx-selfcheck-module")
	artifact, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(artifact)
	manifest := agentapi.ModuleManifest{
		Name: "nginx-selfcheck", Version: "1.0.0", APIVersion: "action.v1",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: "selfcheck",
		SHA256: hex.EncodeToString(sum[:]),
		Env: map[string]string{
			"NGINX_CONFIG_DIR": "/etc/nginx", "NGINX_CONF_PATH": "/etc/nginx/nginx.conf",
			"NGINX_SITES_AVAILABLE": "/etc/nginx/sites-available", "NGINX_SITES_ENABLED": "/etc/nginx/sites-enabled",
			"NGINX_ACCESS_LOG_PATH": "/var/log/nginx/access.log", "NGINX_ERROR_LOG_PATH": "/var/log/nginx/error.log",
			"NGINX_SBIN_PATH": "/usr/sbin/nginx",
		},
	}
	_, err = h.InstallArtifact(ctx, manifest, artifact)
	return err
}

var _ = errors.New
