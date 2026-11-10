package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// writeBundledControllerArtifacts writes placeholder executables for the
// bundled controller modules, so the host installs them from the real
// installers. The tests only cover the registry contract; the router matrix
// builds and installs the real artifacts.
func writeBundledControllerArtifacts(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, runtime.GOOS+"-"+runtime.GOARCH)
	require.NoError(t, os.MkdirAll(target, 0o755))
	for _, entry := range []string{
		"nginx-license-module", "nginx-geoip-module", "nginx-notify-module",
		"nginx-audit-module", "nginx-ai-module",
		"nginx-selfcheck-controller-module",
		"nginx-terminal-controller-module",
		"nginx-upgrade-module",
		"nginx-cert-store-module",
		"nginx-dns-controller-module",
		"nginx-acme-controller-module",
		"nginx-nginx-management-module",
		"nginx-backup-module",
		"nginx-host-mode-module",
		"nginx-users-ext-module",
		"nginx-nodes-module",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(target, entry), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	}
	t.Setenv("NGINX_UI_MODULES_DIR", root)
}

func TestBuiltinModulesAreRegisteredAndMounted(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	api := engine.Group("/api")
	setup := engine.Group("/api/setup")
	MountBuiltinModules(MountPoints{Public: api, Local: api, Proxy: api, WebSocket: api, Setup: setup, LocalWebSocket: api, Root: engine.Group("")})

	mounted := make(map[string]bool)
	for _, route := range engine.Routes() {
		mounted[route.Method+" "+route.Path] = true
	}
	require.True(t, mounted["GET /api/settings"], "the settings module did not mount its routes")
	require.True(t, mounted["POST /api/login"], "users-base did not mount the public sign-in route")
	require.True(t, mounted["GET /api/user"], "users-base did not mount the local account route")
	require.True(t, mounted["GET /api/users"], "users-base did not mount user management")
	// The external identity API is an artifact now. router/routers.go registers
	// its public routes explicitly, so the builtin mount no longer owns them.
	require.False(t, mounted["GET /api/oidc_uri"], "users-ext is still mounted as a builtin")
	require.False(t, mounted["GET /api/casdoor_uri"], "users-ext is still mounted as a builtin")
	// The nginx management HTTP API is an artifact now. router/routers.go
	// registers its routes explicitly, so the builtin mount no longer owns
	// them.
	require.False(t, mounted["GET /api/sites"], "nginx-management is still mounted as a builtin")
	require.False(t, mounted["GET /api/streams"], "nginx-management is still mounted as a builtin")
	require.False(t, mounted["GET /api/config"], "nginx-management is still mounted as a builtin")
	// The nginx log HTTP API is registered explicitly in router/routers.go.
	// The log-management builtin keeps the page, the public geo boundary route
	// and the streaming WebSocket.
	require.False(t, mounted["GET /api/nginx_logs"], "log-management still mounts the log HTTP API")
	require.False(t, mounted["POST /api/nginx_log"], "log-management still mounts the log page route")
	require.True(t, mounted["GET /api/nginx_log"], "the log streaming WebSocket must stay core-owned")
	require.True(t, mounted["GET /api/nginx_log/geo/boundary/:filename"], "the public geo boundary route must stay core-owned")
	// The certificate API is an artifact now. router/routers.go registers the
	// certificate routes explicitly, so the builtin mount no longer owns them.
	require.False(t, mounted["GET /api/certs"], "cert-store is still mounted as a builtin")
	// The ACME management API is an artifact too; router/routers.go registers
	// its routes explicitly and the issuance WebSocket stays core-owned.
	require.False(t, mounted["GET /api/acme_users"], "acme is still mounted as a builtin")
	require.False(t, mounted["GET /api/dns_credentials"], "acme is still mounted as a builtin")
	require.False(t, mounted["GET /api/certificate/dns_providers"], "acme is still mounted as a builtin")
	require.False(t, mounted["GET /api/upgrade/release"], "upgrade is still mounted as a builtin route")
	// The backup archive and auto-backup API are an artifact now.
	// router/routers.go registers them explicitly, and the core-owned restore
	// routes are registered directly there too, so the builtin mount no longer
	// owns any of them.
	require.False(t, mounted["GET /api/auto_backup"], "backup is still mounted as a builtin")
	require.False(t, mounted["GET /api/backup"], "backup is still mounted as a builtin")
	require.False(t, mounted["POST /api/setup/restore"], "backup still mounts the setup restore route")
	require.False(t, mounted["POST /api/restore"], "backup still mounts the restore route")
	// The host setup wizard is a controller artifact now. router/routers.go
	// registers its routes explicitly, so the builtin mount no longer owns
	// them and removing the artifact really removes the wizard API.
	require.False(t, mounted["GET /api/host/setup/publickey"], "host-mode is still mounted as a builtin")
	require.False(t, mounted["POST /api/host/setup/preview"], "host-mode is still mounted as a builtin")
	// The node and namespace management API is an artifact now.
	// router/routers.go registers its routes explicitly, and the enabled-node
	// WebSocket stays core-owned there, so the builtin mount no longer owns the
	// HTTP surface.
	require.False(t, mounted["GET /api/nodes"], "nodes is still mounted as a builtin")
	require.False(t, mounted["GET /api/namespaces"], "nodes is still mounted as a builtin")
	require.False(t, mounted["GET /api/nodes/enabled"], "the enabled-node WebSocket must stay core-owned")
	// The DNS domain, record and DDNS API is an artifact now.
	// router/routers.go registers its routes explicitly, and the DNS-01
	// challenge actions stay core-owned there, so the builtin mount no longer
	// owns the CRUD surface.
	require.False(t, mounted["GET /api/dns/domains"], "dns is still mounted as a builtin")
	require.False(t, mounted["GET /api/dns/ddns"], "dns is still mounted as a builtin")
	require.False(t, mounted["POST /api/dns/challenge/present"], "dns still mounts the challenge route")
	// The terminal PTY and the self-check routes are registered explicitly in
	// router/routers.go and served by controller artifacts, not through a
	// builtin mount.
	require.False(t, mounted["GET /api/pty"], "terminal is still mounted as a builtin")
	require.False(t, mounted["GET /api/self_check"], "selfcheck is still mounted as a builtin")

	requirements := LocalModuleRequirements()
	// The management artifact keeps the capability contract of the builtin it
	// replaced.
	require.Equal(t, "node", requirements["nginx-management"].Scopes["files"])
	require.Equal(t, "local", requirements["nginx-management"].Scopes["settings"])
	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("settings")
	require.True(t, ok)
	require.True(t, state.Builtin)
	require.True(t, state.Mandatory)
	require.True(t, state.Installed)
	require.True(t, state.Enabled)
	require.Equal(t, "healthy", state.Health)
	require.Equal(t, []string{"settings"}, state.Provides)
	require.ErrorIs(t, host.Disable("settings"), coremodules.ErrMandatory)

	users, ok := host.Status("users-base")
	require.True(t, ok)
	require.True(t, users.Builtin)
	require.True(t, users.Mandatory)
	require.Equal(t, []string{"auth"}, users.Provides)
	require.ErrorIs(t, host.Disable("users-base"), coremodules.ErrMandatory)

	// The external identity surface is a controller artifact now. The artifact
	// keeps the hard dependency on the users-base builtin.
	ext, ok := host.Status("users-ext")
	require.True(t, ok, "the users-ext artifact was not installed")
	require.False(t, ext.Builtin, "users-ext is still compiled into the core")
	require.True(t, ext.Installed)
	require.True(t, ext.Enabled)
	require.False(t, ext.Mandatory)
	require.Equal(t, []string{"users-base"}, ext.Dependencies)
	require.Equal(t, []string{"http"}, ext.Permissions)
	require.Empty(t, ext.Pages, "the users-ext artifact renders no page of its own")
	require.Empty(t, ext.Features, "the users-ext artifact declares no feature flag")
	extPrefixes := make([]string, 0, len(ext.LegacyRoutes))
	for _, route := range ext.LegacyRoutes {
		extPrefixes = append(extPrefixes, route.Prefix)
	}
	require.ElementsMatch(t,
		[]string{"/api/casdoor_uri", "/api/casdoor_callback", "/api/oidc_uri", "/api/oidc_callback"},
		extPrefixes,
		"the artifact must claim exactly the five public identity routes")

	// The nginx management API is an artifact now. The core keeps the
	// WebSocket routes and the stateful reads, and router/routers.go registers
	// the HTTP routes explicitly.
	management, ok := host.Status("nginx-management")
	require.True(t, ok, "the nginx-management artifact was not installed")
	require.False(t, management.Builtin, "nginx-management is still compiled into the core")
	require.True(t, management.Installed)
	require.True(t, management.Enabled)
	require.False(t, management.Mandatory)
	require.Equal(t, []string{"files", "settings"}, management.Capabilities)
	require.Equal(t, "node", management.CapabilityScopes["files"])
	require.Equal(t, "local", management.CapabilityScopes["settings"])
	require.Contains(t, management.Permissions, "http")
	require.Contains(t, management.Permissions, "ui")
	require.NotContains(t, management.Permissions, "websocket",
		"the site navigation, HTTPS onboarding and upstream availability WebSockets stay core-owned")
	require.Equal(t, []string{"/sites", "/snippets", "/streams", "/access-lists", "/config", "/upstream", "/ingresses"}, management.Pages)
	require.True(t, host.CapabilityAvailable("settings"))
	require.True(t, host.CapabilityAvailable("auth"))
	// The files artifact installs on demand, so it is not a local provider yet.
	require.False(t, host.CapabilityAvailable("files"))

	logs, ok := host.Status("log-management")
	require.True(t, ok)
	require.True(t, logs.Builtin)
	require.False(t, logs.Mandatory)
	require.Equal(t, []string{"nginx_log"}, logs.Features)
	require.Equal(t, []string{"/nginx_log"}, logs.Pages)
	require.Equal(t, []string{"logs"}, logs.Capabilities)
	require.Equal(t, []string{"http", "ui"}, logs.Permissions)

	// The certificate API is an artifact now. The core keeps the certificate
	// record provider, the runtime-node fallback and the revocation WebSocket.
	certs, ok := host.Status("cert-store")
	require.True(t, ok, "the cert-store artifact was not installed")
	require.False(t, certs.Builtin, "cert-store is still compiled into the core")
	require.True(t, certs.Installed)
	require.True(t, certs.Enabled)
	require.Equal(t, []string{"certificates"}, certs.Provides)
	require.Equal(t, []string{"files"}, certs.Capabilities)
	require.Equal(t, "local", certs.CapabilityScopes["files"])
	require.Equal(t, []string{"certificates"}, certs.Features)
	require.Equal(t, []string{"/certificates"}, certs.Pages)
	require.Contains(t, certs.Permissions, "http")
	require.Contains(t, certs.Permissions, "ui")
	require.NotContains(t, certs.Permissions, "websocket", "the revocation WebSocket stays core-owned")
	require.True(t, host.CapabilityAvailable("certificates"))

	// The ACME management API is an artifact now. The core keeps the account
	// and DNS credential storage providers, the runtime-node fallback and the
	// certificate issuance WebSocket.
	acmeModule, ok := host.Status("acme")
	require.True(t, ok, "the acme artifact was not installed")
	require.False(t, acmeModule.Builtin, "acme is still compiled into the core")
	require.True(t, acmeModule.Installed)
	require.True(t, acmeModule.Enabled)
	require.Equal(t, []string{"acme"}, acmeModule.Provides)
	require.Equal(t, []string{"dns", "settings"}, acmeModule.Capabilities)
	require.Equal(t, "local", acmeModule.CapabilityScopes["dns"])
	require.Equal(t, "local", acmeModule.CapabilityScopes["settings"])
	require.Contains(t, acmeModule.Permissions, "http")
	require.NotContains(t, acmeModule.Permissions, "websocket",
		"the certificate issuance WebSocket stays core-owned")
	require.True(t, host.CapabilityAvailable("acme"))
	require.True(t, host.CapabilityAvailable("dns"), "the dns artifact provides the dns capability")

	require.NoError(t, host.SetEnabled("nginx-management", true))
	management, _ = host.Status("nginx-management")
	require.True(t, management.Enabled)
	require.True(t, host.BuiltinAvailable("settings"))
}

// TestCertStoreInstallerExportsCoreConfigPath pins the module environment the
// artifact needs to load the same app.ini and database as the core.
func TestCertStoreInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("cert-store")
	require.True(t, ok, "the cert-store artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

// TestAcmeInstallerExportsCoreConfigPath pins the module environment the
// artifact needs to load the same app.ini, crypto secret and database as the
// core.
func TestAcmeInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("acme")
	require.True(t, ok, "the acme artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

// TestDNSInstallerExportsCoreConfigPath pins the module environment the
// artifact needs to load the same app.ini and database as the core.
func TestDNSInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("dns")
	require.True(t, ok, "the dns artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

// TestNodesInstallerExportsCoreConfigPath pins the module environment the nodes
// artifact needs to load the same app.ini, node settings and database as the
// core.
func TestNodesInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("nodes")
	require.True(t, ok, "the nodes artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

// TestNginxManagementInstallerExportsCoreConfigPath pins the module
// environment the artifact needs to load the same app.ini, nginx paths and
// database as the core.
func TestNginxManagementInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("nginx-management")
	require.True(t, ok, "the nginx-management artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

// TestBackupInstallerExportsCoreConfigPath pins the module environment the
// artifact needs to load the same app.ini, database and backup settings as the
// core.
func TestBackupInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("backup")
	require.True(t, ok, "the backup artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

// TestHostModeInstallerExportsCoreConfigPath pins the module environment the
// host setup wizard needs: the handlers read the host and nginx settings from
// app.ini, and the artifact process starts in the modules directory.
func TestHostModeInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[nginx]\nConfigDir = /tmp/nginx\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("host-mode")
	require.True(t, ok, "the host-mode artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
}

func TestLocalPagesExposeModuleRoutes(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	pages := LocalPages()
	byPath := make(map[string]LocalPage, len(pages))
	for _, page := range pages {
		byPath[page.Path] = page
	}
	require.Equal(t, "settings", byPath["/preference"].Module)
	require.True(t, byPath["/preference"].Enabled)
	require.Equal(t, "upgrade", byPath["/system/upgrade"].Module)
	require.True(t, byPath["/system/upgrade"].Enabled)
	require.Equal(t, "host-mode", byPath["/preference/nginx-host-setup"].Module)
	require.True(t, byPath["/preference/nginx-host-setup"].Enabled)
	require.Equal(t, "nginx-management", byPath["/sites"].Module)
	require.Equal(t, "cert-store", byPath["/certificates"].Module)
	require.True(t, byPath["/certificates"].Enabled)
	require.Equal(t, "backup", byPath["/backup"].Module)
	require.True(t, byPath["/backup"].Enabled)
	require.Equal(t, "dns", byPath["/dns"].Module)
	require.True(t, byPath["/dns"].Enabled)
	require.Equal(t, "nodes", byPath["/nodes"].Module)
	require.True(t, byPath["/nodes"].Enabled)
	require.Equal(t, "nodes", byPath["/namespaces"].Module)
	require.True(t, byPath["/namespaces"].Enabled)

	require.True(t, byPath["/preference"].Enabled, "settings page stays enabled")
}

func TestAcmeIsDecoupledFromCertStore(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	host, err := getHost()
	require.NoError(t, err)

	acmeModule, ok := host.Status("acme")
	require.True(t, ok, "the acme artifact was not installed")
	require.False(t, acmeModule.Builtin, "acme is still compiled into the core")
	require.Empty(t, acmeModule.Dependencies, "acme still depends on a module")
	require.Equal(t, []string{"dns", "settings"}, acmeModule.Capabilities)

	// The certificate record service lives in the core, so disabling the
	// cert-store management module no longer cascades into acme. Both modules
	// are artifacts now: disabling one keeps its files so it can be re-enabled.
	require.NoError(t, host.SetEnabled("cert-store", false))
	certState, ok := host.Status("cert-store")
	require.True(t, ok)
	require.True(t, certState.Installed)
	require.False(t, certState.Enabled)

	acmeModule, ok = host.Status("acme")
	require.True(t, ok)
	require.True(t, acmeModule.Installed, "acme was uninstalled with cert-store")
	require.True(t, acmeModule.Enabled, "acme was disabled with cert-store")

	require.NoError(t, host.SetEnabled("cert-store", true))
	certState, _ = host.Status("cert-store")
	require.True(t, certState.Installed)
	require.True(t, certState.Enabled)
}

// TestUsersExtInstallerExportsCoreConfigPath pins the module environment the
// users-ext artifact needs to load the same app.ini and database as the core.
// The artifact reads the user and session tables the users-base builtin owns,
// so the installer also declares the hard dependency.
func TestUsersExtInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[database]\nName = database\n"), 0o644))
	cSettings.ConfPath = confPath

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("users-ext")
	require.True(t, ok, "the users-ext artifact was not installed")
	require.Equal(t, confPath, state.Env["NGINX_UI_CONFIG_PATH"])
	require.Equal(t, []string{"users-base"}, state.Dependencies)
}
