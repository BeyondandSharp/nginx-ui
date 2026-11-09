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
		"nginx-metrics-display-module", "nginx-audit-module", "nginx-ai-module",
		"nginx-selfcheck-controller-module",
		"nginx-terminal-controller-module",
		"nginx-upgrade-module",
		"nginx-cert-store-module",
		"nginx-dns-controller-module",
		"nginx-acme-controller-module",
		"nginx-nginx-management-module",
		"nginx-log-store-module",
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
	// The nginx log HTTP API moved into the log-store daemon artifact;
	// router/routers.go registers its routes explicitly. The log-management
	// builtin keeps the page, the public geo boundary route and the streaming
	// WebSocket.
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
	// The dashboard capability comes from the installed metrics-display
	// artifact, not from a compiled module.
	require.Equal(t, "node", requirements["metrics-display"].Scopes["metrics"])
	// The public maintenance page is registered by router/routers.go, not by
	// the builtin mount.
	require.False(t, mounted["GET /pages/maintenance"], "the maintenance page is still mounted as a builtin")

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

	// The indexer, searcher and analytics service are the log-store daemon
	// artifact now. It provides the logs capability the log-management page
	// consumes; the page itself stays builtin.
	store, ok := host.Status("log-store")
	require.True(t, ok, "the log-store artifact was not installed")
	require.False(t, store.Builtin, "log-store is still compiled into the core")
	require.True(t, store.Installed)
	require.True(t, store.Enabled)
	require.Equal(t, "daemon", store.Runtime)
	require.Equal(t, []string{"logs"}, store.Provides)
	require.Equal(t, []string{"files", "settings"}, store.Capabilities)
	require.Equal(t, "local", store.CapabilityScopes["files"])
	require.Equal(t, "local", store.CapabilityScopes["settings"])
	require.Contains(t, store.Permissions, "http")
	require.NotContains(t, store.Permissions, "websocket",
		"the log streaming WebSocket stays core-owned")
	require.Empty(t, store.Features, "the log page feature belongs to log-management")
	legacyPrefixes := make([]string, 0, len(store.LegacyRoutes))
	for _, route := range store.LegacyRoutes {
		legacyPrefixes = append(legacyPrefixes, route.Prefix)
	}
	require.Contains(t, legacyPrefixes, "/api/nginx_log")
	require.Contains(t, legacyPrefixes, "/api/nginx_logs")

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

	// The self-check API is an artifact now. The setup routes and the
	// runtime-node fallback stay in the core and are registered by
	// router/routers.go, so the builtin mount no longer owns them.
	selfcheckModule, ok := host.Status("selfcheck")
	require.True(t, ok, "the selfcheck artifact was not installed")
	require.False(t, selfcheckModule.Builtin, "selfcheck is still compiled into the core")
	require.True(t, selfcheckModule.Installed)
	require.True(t, selfcheckModule.Enabled)
	require.Equal(t, []string{"selfcheck"}, selfcheckModule.Provides)
	require.Equal(t, []string{"settings"}, selfcheckModule.Capabilities)
	require.Equal(t, "local", selfcheckModule.CapabilityScopes["settings"])
	require.Equal(t, []string{"selfcheck"}, selfcheckModule.Features)
	require.Equal(t, []string{"/system/self_check"}, selfcheckModule.Pages)
	require.Contains(t, selfcheckModule.Permissions, "websocket")

	// The terminal PTY is an artifact now. The core keeps the runtime-agent
	// proxy and the caller gates in router/routers.go.
	terminalModule, ok := host.Status("terminal")
	require.True(t, ok, "the terminal artifact was not installed")
	require.False(t, terminalModule.Builtin, "terminal is still compiled into the core")
	require.True(t, terminalModule.Installed)
	require.True(t, terminalModule.Enabled)
	require.Equal(t, "duplex", terminalModule.Runtime)
	require.Equal(t, []string{"terminal"}, terminalModule.Provides)
	require.Equal(t, []string{"auth"}, terminalModule.Capabilities)
	require.Equal(t, []string{"terminal"}, terminalModule.Features)
	require.Equal(t, []string{"/terminal"}, terminalModule.Pages)
	require.Contains(t, terminalModule.Permissions, "websocket")
	require.Contains(t, terminalModule.Permissions, "secrets")
	require.Contains(t, terminalModule.Permissions, "ui")
	require.Len(t, terminalModule.LegacyRoutes, 1)
	require.Equal(t, "/api/pty", terminalModule.LegacyRoutes[0].Prefix)
	require.True(t, host.CapabilityAvailable("terminal"))

	// The DNS domain, record and DDNS API is an artifact now. The core keeps
	// the DNS domain storage provider, the runtime-node fallback and the
	// DNS-01 challenge routes.
	dnsModule, ok := host.Status("dns")
	require.True(t, ok, "the dns artifact was not installed")
	require.False(t, dnsModule.Builtin, "dns is still compiled into the core")
	require.True(t, dnsModule.Installed)
	require.True(t, dnsModule.Enabled)
	require.Equal(t, []string{"dns"}, dnsModule.Provides)
	require.Equal(t, []string{"settings"}, dnsModule.Capabilities)
	require.Equal(t, "local", dnsModule.CapabilityScopes["settings"])
	require.Equal(t, []string{"dns"}, dnsModule.Features)
	require.Equal(t, []string{"/dns"}, dnsModule.Pages)
	require.Contains(t, dnsModule.Permissions, "http")
	require.Contains(t, dnsModule.Permissions, "ui")
	require.Contains(t, dnsModule.Permissions, "secrets")
	dnsPrefixes := make([]string, 0, len(dnsModule.LegacyRoutes))
	for _, route := range dnsModule.LegacyRoutes {
		dnsPrefixes = append(dnsPrefixes, route.Prefix)
	}
	require.ElementsMatch(t, []string{"/api/dns/domains", "/api/dns/ddns"}, dnsPrefixes,
		"the artifact must claim the CRUD prefixes only; the challenge routes stay core-owned")
	require.True(t, host.CapabilityAvailable("dns"), "the dns artifact should provide the dns capability")

	// The node and namespace management API is an artifact now. The core keeps
	// the enabled-node WebSocket, the node transport, the credential crypto
	// helpers and the analytic node status poller.
	nodesModule, ok := host.Status("nodes")
	require.True(t, ok, "the nodes artifact was not installed")
	require.False(t, nodesModule.Builtin, "nodes is still compiled into the core")
	require.True(t, nodesModule.Installed)
	require.True(t, nodesModule.Enabled)
	require.Equal(t, []string{"nodes"}, nodesModule.Provides)
	require.Equal(t, []string{"files", "certificates"}, nodesModule.Capabilities)
	require.Equal(t, "local", nodesModule.CapabilityScopes["files"])
	require.Equal(t, "local", nodesModule.CapabilityScopes["certificates"])
	require.Equal(t, []string{"/nodes", "/namespaces"}, nodesModule.Pages)
	require.Contains(t, nodesModule.Permissions, "http")
	require.Contains(t, nodesModule.Permissions, "websocket")
	require.Contains(t, nodesModule.Permissions, "secrets")
	nodesPrefixes := make([]string, 0, len(nodesModule.LegacyRoutes))
	for _, route := range nodesModule.LegacyRoutes {
		nodesPrefixes = append(nodesPrefixes, route.Prefix)
	}
	require.ElementsMatch(t,
		[]string{"/api/nodes", "/api/node/pair", "/api/node/credentials", "/api/node_inventory_summary", "/api/namespaces", "/api/namespace"},
		nodesPrefixes,
		"the artifact must claim the HTTP surface only and leave GET /api/node core-owned")

	// The host setup wizard is an artifact now. The SSH transport, the setup
	// service, the nginx host runner state and the settings ownership stay in
	// the core.
	hostMode, ok := host.Status("host-mode")
	require.True(t, ok, "the host-mode artifact was not installed")
	require.False(t, hostMode.Builtin, "host-mode is still compiled into the core")
	require.True(t, hostMode.Installed)
	require.True(t, hostMode.Enabled)
	require.Equal(t, []string{"host-mode"}, hostMode.Provides)
	require.Equal(t, []string{"files"}, hostMode.Capabilities)
	require.Equal(t, "local", hostMode.CapabilityScopes["files"])
	require.Contains(t, hostMode.Permissions, "http")
	require.Contains(t, hostMode.Permissions, "secrets")
	require.Equal(t, []string{"/preference/nginx-host-setup"}, hostMode.Pages)
	hostModePrefixes := make([]string, 0, len(hostMode.LegacyRoutes))
	for _, route := range hostMode.LegacyRoutes {
		hostModePrefixes = append(hostModePrefixes, route.Prefix)
	}
	require.ElementsMatch(t, []string{"/api/host/setup"}, hostModePrefixes,
		"the artifact must claim only the host setup surface")

	// The AI surface is an artifact now. Its installer runs from getHost, and
	// the MCP transport/managed service tokens moved to router/routers.go.
	aiModule, ok := host.Status("ai")
	require.True(t, ok, "the ai artifact was not installed")
	require.False(t, aiModule.Builtin, "ai is still compiled into the core")
	require.True(t, aiModule.Installed)
	require.True(t, aiModule.Enabled)
	require.Contains(t, aiModule.Capabilities, "store:ai/sessions")
	require.Contains(t, aiModule.Capabilities, "store:ai/config")
	require.Contains(t, aiModule.Permissions, "secrets")

	// The backup archive and auto-backup API are an artifact now. The core
	// keeps the archive service, the restore code, the cron/runner and the
	// auto-backup storage provider, and router/routers.go registers the
	// core-owned restore routes directly.
	backupModule, ok := host.Status("backup")
	require.True(t, ok, "the backup artifact was not installed")
	require.False(t, backupModule.Builtin, "backup is still compiled into the core")
	require.True(t, backupModule.Installed)
	require.True(t, backupModule.Enabled)
	require.Equal(t, []string{"backup"}, backupModule.Provides)
	require.Equal(t, []string{"files"}, backupModule.Capabilities)
	require.Equal(t, "local", backupModule.CapabilityScopes["files"])
	require.Equal(t, []string{"/backup"}, backupModule.Pages)
	require.Contains(t, backupModule.Permissions, "http")
	require.Contains(t, backupModule.Permissions, "secrets")
	backupPrefixes := make([]string, 0, len(backupModule.LegacyRoutes))
	for _, route := range backupModule.LegacyRoutes {
		backupPrefixes = append(backupPrefixes, route.Prefix)
	}
	require.ElementsMatch(t, []string{"/api/backup", "/api/auto_backup"}, backupPrefixes,
		"the artifact must claim only the moved routes; restore stays core-owned")
	require.True(t, host.CapabilityAvailable("backup"))

	// The upgrade discovery API is an artifact too. The WebSocket upgrade
	// execution stays core-owned in router/routers.go.
	upgradeModule, ok := host.Status("upgrade")
	require.True(t, ok, "the upgrade artifact was not installed")
	require.False(t, upgradeModule.Builtin, "upgrade is still compiled into the core")
	require.True(t, upgradeModule.Installed)
	require.True(t, upgradeModule.Enabled)
	require.Equal(t, []string{"upgrade"}, upgradeModule.Provides)
	require.Contains(t, upgradeModule.Permissions, "http")
	require.NotContains(t, upgradeModule.Permissions, "websocket")
	require.Contains(t, upgradeModule.Pages, "/system/upgrade")

	display, ok := host.Status("metrics-display")
	require.True(t, ok, "the metrics-display artifact was not installed")
	require.False(t, display.Builtin, "metrics-display is still compiled into the core")
	require.True(t, display.Installed)
	require.True(t, display.Enabled)
	require.Equal(t, []string{"dashboard"}, display.Features)
	require.Contains(t, display.Capabilities, "metrics")
	require.Contains(t, display.Capabilities, "store:metrics/analytics")

	// Disabling the management artifact leaves its files in place and only
	// flips the registry state; the router matrix proves the routes answer 404
	// while it is disabled.
	require.NoError(t, host.SetEnabled("nginx-management", false))
	management, _ = host.Status("nginx-management")
	require.True(t, management.Installed)
	require.False(t, management.Enabled)
	require.NoError(t, host.SetEnabled("nginx-management", true))
	management, _ = host.Status("nginx-management")
	require.True(t, management.Enabled)
	require.True(t, host.BuiltinAvailable("settings"))
}

func TestLocalUIFeatureStateTracksDisplayModules(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	state := LocalUIFeatureState()
	require.True(t, state["dashboard"], "the display artifact should enable the dashboard feature")
	require.True(t, state["selfcheck"], "the selfcheck artifact should enable the self-check feature")

	host, err := getHost()
	require.NoError(t, err)
	require.NoError(t, host.SetEnabled("metrics-display", false))
	require.False(t, LocalUIFeatureState()["dashboard"], "a disabled display module must hide the dashboard")
}

// TestSelfcheckInstallerExportsCoreConfigPath pins the module environment the
// artifact needs to load the core settings before it runs the in-process
// checks. A relative -config value is resolved against the core working
// directory because the module process starts in the modules directory.
func TestSelfcheckInstallerExportsCoreConfigPath(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	cSettings.ConfPath = filepath.Join(t.TempDir(), "app.ini")

	host, err := getHost()
	require.NoError(t, err)
	state, ok := host.Status("selfcheck")
	require.True(t, ok, "the selfcheck artifact was not installed")
	require.Equal(t, cSettings.ConfPath, state.Env["NGINX_UI_CONFIG_PATH"])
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

// TestLogStoreInstallerExportsCoreConfigPath pins the module environment the
// daemon needs to load the same app.ini, database and log settings as the core.
func TestLogStoreInstallerExportsCoreConfigPath(t *testing.T) {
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
	state, ok := host.Status("log-store")
	require.True(t, ok, "the log-store artifact was not installed")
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
	require.Equal(t, "metrics-display", byPath["/dashboard"].Module)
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

	host, err := getHost()
	require.NoError(t, err)
	require.NoError(t, host.SetEnabled("metrics-display", false))
	byPath = make(map[string]LocalPage)
	for _, page := range LocalPages() {
		byPath[page.Path] = page
	}
	require.False(t, byPath["/dashboard"].Enabled, "a disabled display module must disable its page")
	require.True(t, byPath["/preference"].Enabled, "other module pages stay enabled")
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

func TestLogCollectIsDecoupledFromLogStore(t *testing.T) {
	resetHostForTest()
	t.Cleanup(resetHostForTest)
	t.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(t.TempDir(), "plugins"))
	writeBundledControllerArtifacts(t)

	host, err := getHost()
	require.NoError(t, err)

	collect, ok := host.Status("log-collect")
	require.True(t, ok)
	require.Empty(t, collect.Dependencies, "log-collect still hard-depends on log-store")
	require.Equal(t, []string{"logs"}, collect.Capabilities)
	require.Equal(t, "local", collect.CapabilityScopes["logs"])

	// log-store is a real artifact now, so an uninstall removes its files and
	// stops its process instead of only flipping a builtin registry bit.
	store, ok := host.Status("log-store")
	require.True(t, ok, "the log-store artifact was not installed")
	require.Equal(t, "daemon", store.Runtime)
	artifactPath := filepath.Join(os.Getenv("NGINX_UI_PLUGINS_DIR"), "log-store", "1.0.0", "nginx-log-store-module")
	require.FileExists(t, artifactPath)
	require.NoError(t, host.Disable("log-store"))
	_, ok = host.Status("log-store")
	require.False(t, ok, "an uninstalled artifact must disappear from the registry")
	require.NoFileExists(t, artifactPath, "an uninstall must remove the artifact files")

	// The store is a soft capability: removing it does not cascade into
	// log-collect, whose indexing job skips while no store is running.
	collect, ok = host.Status("log-collect")
	require.True(t, ok)
	require.True(t, collect.Installed, "log-collect was uninstalled with log-store")
	require.True(t, collect.Enabled, "log-collect was disabled with log-store")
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
