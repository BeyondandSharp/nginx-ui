package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// EnsureBundledControllerModules installs optional controller modules shipped
// as artifacts. Missing artifacts leave the capability unavailable.
func EnsureBundledControllerModules() error {
	host, err := getHost()
	if err != nil || host == nil {
		return err
	}
	_ = installLicenseModule(host)
	_ = installGeoIPModule(host)
	_ = installNotifyModule(host)
	_ = installAIModule(host)
	return nil
}

func installLicenseModule(host *coremodules.Host) error {
	const name, entry = "license", "nginx-license-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256: hex.EncodeToString(sum[:]), Permissions: []string{"http"},
		Provides: []string{"license"}, LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/licenses"}},
	}, artifact)
	return err
}

func installGeoIPModule(host *coremodules.Host) error {
	const name, entry = "geoip", "nginx-geoip-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled {
		hasWS := false
		for _, permission := range state.Permissions {
			if permission == "websocket" {
				hasWS = true
				break
			}
		}
		if hasWS {
			return nil
		}
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256: hex.EncodeToString(sum[:]), Permissions: []string{"http", "websocket"},
		Provides: []string{"geoip"}, LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/geolite"}},
	}, artifact)
	return err
}

// installNotifyModule installs the notify controller artifact. The core keeps
// the notify/notifications and notify/channels collections, so the artifact
// only needs a storage grant, and notification delivery never depends on it.
func installNotifyModule(host *coremodules.Host) error {
	const name, entry = "notify", "nginx-notify-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "store:notify/notifications") {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:       hex.EncodeToString(sum[:]),
		Permissions:  []string{"http", "database", "secrets"},
		Capabilities: []string{"store:notify/notifications", "store:notify/channels"},
		Pages:        []string{"/notifications"},
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/notifications"},
			{Prefix: "/api/external_notifies"},
		},
	}, artifact)
	return err
}

// installAIModule installs the AI controller artifact. It is intentionally
// inert while the ai builtin is still registered: a host refuses an artifact
// whose name belongs to a builtin, so the function returns early and the
// compiled module keeps serving. Activating the artifact needs one change that
// also removes ai from internal/builtinmodules, registers the migrated routes
// in router/routers.go and adds a streaming transport for POST /api/llm, which
// the buffered http action cannot serve today.
func installAIModule(host *coremodules.Host) error {
	const name, entry = "ai", "nginx-ai-module"
	if state, ok := host.Status(name); ok && state.Builtin {
		return nil
	}
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "store:ai/sessions") {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http", "websocket", "database", "secrets"},
		Provides:    []string{"ai"},
		Capabilities: []string{
			"settings", "store:ai/sessions", "store:ai/config",
		},
		CapabilityScopes: map[string]string{"settings": "local"},
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/llm"},
			{Prefix: "/api/llm_sessions"},
			{Prefix: "/api/llm_messages"},
			{Prefix: "/api/code_completion"},
			{Prefix: "/api/generate_title"},
		},
	}, artifact)
	return err
}
