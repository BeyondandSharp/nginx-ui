package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/settings"
)

// localModuleSpec describes one module shipped with the core. Every node runs
// the same artifact set; a full node installs them into its own module host,
// a headless node installs them into its data directory.
type localModuleSpec struct {
	Name         string
	Entry        string
	Artifact     string
	APIVersion   string
	Runtime      string
	Workers      int
	Features     []string
	Pages        []string
	Settings     []agentapi.ModuleSetting
	Dependencies []string
	Permissions  []string
	Routes       []agentapi.ModuleRoute
	LegacyRoutes []agentapi.ModuleLegacyRoute
	Menu         []agentapi.ModuleMenu
	Provides     []string
	Capabilities []string
	Env          func() map[string]string
}

// localModuleSpecs is the canonical list of bundled modules.
var localModuleSpecs = []localModuleSpec{
	{Name: "metrics-collect", Entry: "collector", Artifact: "nginx-performance-collector", APIVersion: "collect.v1", Runtime: "worker", Provides: []string{"metrics"}, Env: localCollectorEnv},
	{Name: "log-display", Entry: "log", Artifact: "nginx-log-module", APIVersion: "action.v1", Runtime: "worker", Provides: []string{"logs"}, Env: localNginxLogEnv},
	{Name: "log-index", Entry: "log-index", Artifact: "nginx-log-index-module", APIVersion: "action.v1", Runtime: "worker", Workers: 1, Provides: []string{"log-index"}, Env: localNginxLogEnv},
	{Name: "terminal-node", Entry: "terminal", Artifact: "nginx-terminal-module", APIVersion: "duplex.v1", Runtime: "duplex", Features: []string{"terminal"}, Pages: []string{"/terminal"}, Provides: []string{"terminal"}, LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/pty"}}, Env: localTerminalEnv},
	{Name: "dns-node", Entry: "dns", Artifact: "nginx-dns-module", APIVersion: "action.v1", Runtime: "worker", Provides: []string{"dns"}, Settings: localDNSSettings, Env: localNginxEnv},
	{Name: "acme-node", Entry: "acme", Artifact: "nginx-acme-module", APIVersion: "action.v1", Runtime: "worker", Provides: []string{"acme"}, Env: localNginxEnv},
	{Name: "nginx-reboot", Entry: "reboot", Artifact: "nginx-reboot-module", APIVersion: "action.v1", Env: localNginxEnv},
	{Name: "selfcheck-node", Entry: "selfcheck", Artifact: "nginx-selfcheck-module", APIVersion: "action.v1", Runtime: "worker", Features: []string{"selfcheck"}, Pages: []string{"/system/self_check"}, Provides: []string{"selfcheck"}, Env: localNginxEnv},
	{Name: "files", Entry: "files", Artifact: "nginx-files-module", APIVersion: "action.v1", Runtime: "worker", Provides: []string{"files"}, Env: localFilesEnv},
	// The local full core is the local node (node key 0): its nginx-management
	// records and files live in the same node module the runtime agents use, so
	// the controller no longer persists them in its own tables.
	{Name: "nginx-management-node", Entry: "nginx-management-node-module", Artifact: "nginx-management-node-module", APIVersion: "action.v1", Runtime: "worker", Permissions: []string{"action", "http"}, Provides: []string{"nginx-management"}, Env: localNginxEnv},
	// The local full core is the local node (node key 0) for certificates too:
	// the certificate records, files and sealed material live in the same node
	// module a runtime agent runs, and the controller only seeds it, dispatches
	// renewal.run and reads the transitional aggregate. The host adds
	// NGINX_UI_NODE_DB_ROOT to the module environment, so the module keeps its
	// database below the module data root.
	{Name: "cert-store-node", Entry: "nginx-cert-store-node-module", Artifact: "nginx-cert-store-node-module", APIVersion: "action.v1", Runtime: "worker", Permissions: []string{"action"}, Provides: []string{"certificates"}},
	{Name: "logrotate", Entry: "logrotate", Artifact: "nginx-logrotate-module", APIVersion: "action.v1", Runtime: "worker", Permissions: []string{"action"}},
	{Name: "geolite", Entry: "geolite", Artifact: "nginx-geolite-module", APIVersion: "action.v1", Runtime: "worker", Permissions: []string{"action", "http", "websocket"}, Provides: []string{"geoip"}, LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/geolite"}}},
	{Name: "metrics-history", Entry: "metrics-history", Artifact: "nginx-metrics-history-module", APIVersion: "action.v1", Runtime: "worker", Permissions: []string{"action"}, Provides: []string{"metrics-history"}},
}

func localModuleSpecByName(name string) (localModuleSpec, bool) {
	for _, spec := range localModuleSpecs {
		if spec.Name == name {
			return spec, true
		}
	}
	return localModuleSpec{}, false
}

func localModuleFeatureList(name string) []string {
	if spec, ok := localModuleSpecByName(name); ok {
		return spec.Features
	}
	return nil
}

var localDNSSettings = []agentapi.ModuleSetting{
	{Key: "resolver", Title: "DNS resolver", Type: "string",
		Description: "Address of the resolver used for checks, for example 1.1.1.1:53. Empty uses the system resolver."},
}

func firstNonEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// localNginxEnv is the environment shared by modules that operate on the local
// nginx installation.
func localNginxEnv() map[string]string {
	nginx := settings.NginxSettings
	configDir := firstNonEmpty(nginx.ConfigDir, "/etc/nginx")
	return map[string]string{
		"NGINX_CONFIG_DIR":        configDir,
		"NGINX_CONF_PATH":         firstNonEmpty(nginx.ConfigPath, filepath.Join(configDir, "nginx.conf")),
		"NGINX_PID_PATH":          firstNonEmpty(nginx.PIDPath, "/var/run/nginx.pid"),
		"NGINX_SBIN_PATH":         firstNonEmpty(nginx.SbinPath, "/usr/sbin/nginx"),
		"NGINX_ACCESS_LOG_PATH":   firstNonEmpty(nginx.AccessLogPath, "/var/log/nginx/access.log"),
		"NGINX_ERROR_LOG_PATH":    firstNonEmpty(nginx.ErrorLogPath, "/var/log/nginx/error.log"),
		"NGINX_SITES_AVAILABLE":   filepath.Join(configDir, "sites-available"),
		"NGINX_SITES_ENABLED":     filepath.Join(configDir, "sites-enabled"),
		"NGINX_STREAMS_AVAILABLE": filepath.Join(configDir, "streams-available"),
		"NGINX_STREAMS_ENABLED":   filepath.Join(configDir, "streams-enabled"),
		"NGINX_UI_FILE_ROOTS":     strings.Join(localFileRoots(), ","),
	}
}

func localFilesEnv() map[string]string {
	env := localNginxEnv()
	return map[string]string{
		"NGINX_CONF_PATH":     env["NGINX_CONF_PATH"],
		"NGINX_SBIN_PATH":     env["NGINX_SBIN_PATH"],
		"NGINX_UI_FILE_ROOTS": env["NGINX_UI_FILE_ROOTS"],
	}
}

func localNginxLogEnv() map[string]string {
	env := localNginxEnv()
	env["NGINX_LOG_DIRS"] = strings.Join(localLogDirs(), ",")
	return env
}

// localTerminalEnv lets the bundled terminal module honour the configured
// start command; the module shells out to $SHELL.
func localTerminalEnv() map[string]string {
	env := localNginxEnv()
	if start := strings.TrimSpace(settings.TerminalSettings.StartCmd); start != "" {
		env["SHELL"] = start
	}
	return env
}

func localCollectorEnv() map[string]string {
	env := localNginxEnv()
	env["NGINX_STUB_STATUS_URL"] = fmt.Sprintf("http://127.0.0.1:%d/stub_status", settings.NginxSettings.GetStubStatusPort())
	return env
}

func localLogDirs() []string {
	dirs := make([]string, 0)
	for _, dir := range settings.NginxSettings.LogDirWhiteList {
		if strings.TrimSpace(dir) != "" {
			dirs = append(dirs, dir)
		}
	}
	// The configured log files may live outside the whitelist; the module must
	// still read them, so add their directories.
	for _, path := range []string{settings.NginxSettings.AccessLogPath, settings.NginxSettings.ErrorLogPath} {
		if strings.TrimSpace(path) != "" {
			dirs = append(dirs, filepath.Dir(path))
		}
	}
	if len(dirs) == 0 {
		dirs = append(dirs, "/var/log/nginx")
	}
	seen := make(map[string]struct{}, len(dirs))
	unique := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		unique = append(unique, dir)
	}
	return unique
}

// localFileRoots returns the directories a module may touch. Keeping the list
// derived from settings means a non-default nginx layout works without a
// separate module configuration.
func localFileRoots() []string {
	roots := make([]string, 0, 6)
	roots = append(roots, firstNonEmpty(settings.NginxSettings.ConfigDir, "/etc/nginx"))
	roots = append(roots, localLogDirs()...)
	roots = append(roots, "/etc/letsencrypt")
	if maintenance := settings.NginxSettings.GetMaintenanceDir(); strings.TrimSpace(maintenance) != "" {
		roots = append(roots, maintenance)
	}
	seen := make(map[string]struct{}, len(roots))
	unique := make([]string, 0, len(roots))
	for _, root := range roots {
		if _, ok := seen[root]; ok {
			continue
		}
		seen[root] = struct{}{}
		unique = append(unique, root)
	}
	return unique
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func modulesDir() string {
	root := os.Getenv("NGINX_UI_MODULES_DIR")
	if root == "" {
		root = "/etc/nginx-ui/modules"
	}
	return root
}

// localModuleVersion ties a bundled module to the core that shipped it, so an
// upgraded core installs a fresh module version instead of reusing the old
// artifact.
func localModuleVersion() string {
	value := strings.TrimSpace(version.GetVersionInfo().Version)
	if value == "" {
		return "1.0.0"
	}
	sanitized := invalidVersionChars.ReplaceAllString(value, "_")
	if sanitized == "" || !versionFirstChar.MatchString(sanitized) {
		return "v" + sanitized
	}
	return sanitized
}

var (
	invalidVersionChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	versionFirstChar    = regexp.MustCompile(`^[A-Za-z0-9]`)
)

// ensureLocalModule installs a bundled module when it is missing or outdated.
// The common path only reads the registry; the artifact is touched when the
// installed version differs from the running core. A missing artifact is
// reported to the caller so a feature can fall back to its built-in
// implementation.
func ensureLocalModule(ctx context.Context, name string) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	if existing, ok := h.Status(name); ok && existing.Builtin {
		return nil
	}
	spec, ok := localModuleSpecByName(name)
	if !ok {
		// Controller artifacts are installed by their own installers rather
		// than the node-module spec table. A module removed from the manager is
		// reinstalled from the bundled artifact directory here.
		if IsControllerArtifact(name) {
			if err := ensureControllerArtifact(name); err != nil {
				return err
			}
			if existing, ok := h.Status(name); ok && existing.Installed {
				return nil
			}
		}
		return fmt.Errorf("unknown local module %q", name)
	}
	desired := localModuleVersion()
	if existing, ok := h.Status(name); ok && existing.Enabled && existing.Version == desired {
		if agentapi.SameContract(existing, localModuleManifest(spec, desired, "")) {
			return nil
		}
	}
	artifactPath := filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, spec.Artifact)
	artifact, err := os.ReadFile(artifactPath)
	if err != nil {
		if existing, ok := h.Status(name); ok && existing.Enabled {
			return nil
		}
		return err
	}
	manifest := localModuleManifest(spec, desired, sha256Hex(artifact))
	_, err = h.InstallArtifact(ctx, manifest, artifact)
	return err
}

// localModuleManifest builds the manifest of a bundled module from its spec.
func localModuleManifest(spec localModuleSpec, version, sha string) agentapi.ModuleManifest {
	var env map[string]string
	if spec.Env != nil {
		env = spec.Env()
	}
	return agentapi.ModuleManifest{
		Name: spec.Name, Version: version, APIVersion: spec.APIVersion,
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: spec.Entry,
		Env: env, Features: spec.Features, Runtime: spec.Runtime, Workers: spec.Workers,
		Settings: spec.Settings, Dependencies: spec.Dependencies,
		Permissions: spec.Permissions, Routes: spec.Routes,
		LegacyRoutes: spec.LegacyRoutes, Menu: spec.Menu, SHA256: sha,
		Pages:    spec.Pages,
		Provides: spec.Provides, Capabilities: spec.Capabilities,
	}
}
