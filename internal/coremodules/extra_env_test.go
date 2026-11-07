package coremodules

import (
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

func TestModuleEnvIncludesExtraEnv(t *testing.T) {
	host := &Host{
		cfg: Config{DataRoot: t.TempDir(), ExtraEnv: func(agentapi.ModuleManifest) (map[string]string, error) {
			return map[string]string{"NGINX_UI_STORAGE_TOKEN": "token", "NGINX_UI_STORAGE_ENDPOINT": "http://127.0.0.1/request"}, nil
		}},
		modules: map[string]*module{},
		mu:      sync.Mutex{},
	}
	env := host.moduleEnv(agentapi.ModuleManifest{Name: "demo", Version: "1.0.0"})
	require.Contains(t, env, "NGINX_UI_STORAGE_TOKEN=token")
	require.Contains(t, env, "NGINX_UI_STORAGE_ENDPOINT=http://127.0.0.1/request")
}
