package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	upgrademodule "github.com/0xJacky/Nginx-UI/internal/modules/upgrade"
	"github.com/0xJacky/Nginx-UI/internal/modules/upgrade/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/version"
	cSettings "github.com/uozi-tech/cosy/settings"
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
	_ = installAuditModule(host)
	_ = installMetricsDisplayModule(host)
	_ = installUpgradeModule(host)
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

// installMetricsDisplayModule installs the metrics-display controller
// artifact. The core keeps the collector state, the analytics history and the
// node map, so the artifact only needs read-only storage grants and never
// depends on the in-process dashboard handlers. The dashboard page is reported
// by the module registry and disappears when the artifact is removed.
func installMetricsDisplayModule(host *coremodules.Host) error {
	const name, entry = "metrics-display", "nginx-metrics-display-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "store:metrics/analytics") &&
		slices.Contains(state.Permissions, "ui") {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256: hex.EncodeToString(sum[:]),
		// The ui permission keeps the dashboard feature authoritative while a
		// runtime node is selected: the page is rendered by this core even
		// though the analytics data belongs to the node.
		Permissions: []string{"http", "websocket", "database", "ui"},
		Capabilities: []string{
			"store:metrics/analytics", "store:metrics/nodes", "metrics",
		},
		// The display needs a metrics provider at run time, local or remote.
		// It is not a hard dependency: without a provider the page reports the
		// capability as unavailable.
		CapabilityScopes: map[string]string{"metrics": "node"},
		Features:         []string{"dashboard"},
		Pages:            []string{"/dashboard"},
		LegacyRoutes:     []agentapi.ModuleLegacyRoute{{Prefix: "/api/analytic"}},
	}, artifact)
	return err
}

// installAuditModule installs the audit controller artifact. The core keeps
// request recording, the JSONL audit file, rotation and retention, and exposes
// the trail through the read-only audit/events and audit/module-actions
// collections, so the artifact never writes an audit record.
func installAuditModule(host *coremodules.Host) error {
	const name, entry = "audit", "nginx-audit-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "store:audit/events") {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:       hex.EncodeToString(sum[:]),
		Permissions:  []string{"http", "database"},
		Capabilities: []string{"store:audit/events", "store:audit/module-actions"},
		LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/audit"}},
	}, artifact)
	return err
}

// installAIModule installs the AI controller artifact. The core keeps
// authentication, the service-token verification, the MCP transport and the
// ai/sessions and ai/config storage providers, so the artifact only needs the
// storage and secrets grants. POST /api/llm is served by an artifact stream
// through DispatchLegacyStream.
func installAIModule(host *coremodules.Host) error {
	const name, entry = "ai", "nginx-ai-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := localNginxEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "store:ai/sessions") &&
		state.Env["NGINX_CONFIG_DIR"] == env["NGINX_CONFIG_DIR"] {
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
		// The session API validates a configuration path against the nginx
		// configuration directory; an artifact cannot resolve it itself.
		Env: env,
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

// installUpgradeModule installs the upgrade discovery artifact. The actual
// upgrade execution stays in the core because it runs internal/upgrader and
// restarts this process through risefront, so the artifact only serves release
// metadata, the running version and the upgrade channel.
//
// The artifact reads the same app.ini the core uses. The running build and the
// process instance id are exported too: the artifact is built separately from
// the core, and the UI detects a successful upgrade by the instance id
// changing after the restart.
func installUpgradeModule(host *coremodules.Host) error {
	const name, entry = "upgrade", "nginx-upgrade-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	info := version.GetVersionInfo()
	env := map[string]string{
		moduleapi.ConfigPathEnv: cSettings.ConfPath,
		moduleapi.InstanceIDEnv: upgrademodule.InstanceID(),
		moduleapi.VersionEnv:    info.Version,
		moduleapi.BuildIDEnv:    strconv.Itoa(info.BuildId),
		moduleapi.TotalBuildEnv: strconv.Itoa(info.TotalBuild),
		moduleapi.ShortHashEnv:  info.ShortHash,
	}
	// A restart changes the instance id, so an installed artifact with stale
	// metadata is reinstalled even when its version did not change.
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		maps.Equal(state.Env, env) {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http"},
		Provides:    []string{"upgrade"},
		Pages:       []string{"/system/upgrade"},
		Env:         env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/upgrade"},
		},
	}, artifact)
	return err
}
