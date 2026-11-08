//go:build unembed

package router

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// TestModuleManagementOwnsArtifactInstallAndPurge proves that the module
// manager, not the retired plugin host page, is the surface that installs an
// artifact, uninstalls it and purges its private data. The plugin host HTTP
// API stays as a compatibility alias; the module endpoints share the same
// local host.
func TestModuleManagementOwnsArtifactInstallAndPurge(t *testing.T) {
	// The fixture artifact is unstripped and its base64 form exceeds cosy's
	// default 10 MiB request limit; the install endpoint is the one route that
	// legitimately needs a larger body.
	previousPayloadMax := cSettings.ServerSettings.PayloadMaxBytes
	cSettings.ServerSettings.PayloadMaxBytes = -1
	t.Cleanup(func() { cSettings.ServerSettings.PayloadMaxBytes = previousPayloadMax })

	env := setupNotifyExternalization(t)

	response := notifyRequest(t, http.MethodGet, "/api/modules/config", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var config struct {
		SignatureRequired bool `json:"signature_required"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &config))

	// The module was installed by the artifact fixture. Give it private data
	// to prove that purge removes it and a plain uninstall would not.
	dataDir := filepath.Join(os.Getenv("NGINX_UI_MODULE_DATA_ROOT"), "notify")
	require.NoError(t, os.MkdirAll(dataDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "state.json"), []byte("{}"), 0o600))

	response = notifyRequest(t, http.MethodDelete, "/api/modules/notify?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var removed struct {
		Removed []string `json:"removed"`
		Purged  bool     `json:"purged"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &removed))
	require.Contains(t, removed.Removed, "notify")
	require.True(t, removed.Purged)
	require.NoDirExists(t, dataDir)
	require.Equal(t, http.StatusNotFound,
		notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token).Code,
		"the uninstalled module still serves its API")

	// Install the same artifact through the module surface and prove the API
	// is served again.
	artifact, err := os.ReadFile(filepath.Join(
		os.Getenv("NGINX_UI_MODULES_DIR"), runtime.GOOS+"-"+runtime.GOARCH, "nginx-notify-module",
	))
	require.NoError(t, err)
	sum := sha256.Sum256(artifact)
	manifest := map[string]any{
		"name": "notify", "version": "1.0.0", "api_version": "action.v1",
		"runtime": "worker", "goos": runtime.GOOS, "goarch": runtime.GOARCH,
		"entry": "nginx-notify-module", "sha256": hex.EncodeToString(sum[:]),
		"permissions":  []string{"http", "database", "secrets"},
		"capabilities": []string{"store:notify/notifications", "store:notify/channels"},
		"pages":        []string{"/notifications"},
		"legacy_routes": []map[string]string{
			{"prefix": "/api/notifications"},
			{"prefix": "/api/external_notifies"},
		},
	}
	payload, err := json.Marshal(map[string]any{
		"manifest": manifest,
		"artifact": base64.StdEncoding.EncodeToString(artifact),
	})
	require.NoError(t, err)
	response = notifyRequest(t, http.MethodPost, "/api/modules/install", payload, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.False(t, strings.Contains(response.Body.String(), `"message":"`),
		"install returned an error: %s", response.Body.String())

	response = notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
}

// TestControllerArtifactReinstallsFromTheModuleManager covers the reinstall
// half of a real uninstall: a removed controller artifact stays in the
// registry catalog and the module manager's Install action reinstalls it from
// the bundled modules directory.
func TestControllerArtifactReinstallsFromTheModuleManager(t *testing.T) {
	env := setupNotifyExternalization(t)

	response := notifyRequest(t, http.MethodDelete, "/api/modules/notify?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound,
		notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token).Code,
		"the uninstalled module still serves its API")

	response = notifyRequest(t, http.MethodGet, "/api/modules/registry", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var registry struct {
		Modules []struct {
			Name      string `json:"name"`
			Installed bool   `json:"installed"`
			Available bool   `json:"available"`
		} `json:"modules"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &registry))
	found := false
	for _, module := range registry.Modules {
		if module.Name != "notify" {
			continue
		}
		found = true
		require.False(t, module.Installed, "notify is still installed after uninstall")
		require.True(t, module.Available, "notify artifact is unavailable for reinstall")
	}
	require.True(t, found, "the registry dropped the uninstalled controller artifact")

	response = notifyRequest(t, http.MethodPost, "/api/modules/notify/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK,
		notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token).Code,
		"reinstalled module does not serve its API")
}
