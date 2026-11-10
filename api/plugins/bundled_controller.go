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
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	acmecontrollerapi "github.com/0xJacky/Nginx-UI/internal/modules/acme/moduleapi"
	backupmoduleapi "github.com/0xJacky/Nginx-UI/internal/modules/backup/moduleapi"
	certstoremoduleapi "github.com/0xJacky/Nginx-UI/internal/modules/certstore/moduleapi"
	dnscontrollerapi "github.com/0xJacky/Nginx-UI/internal/modules/dns/moduleapi"
	hostmodemoduleapi "github.com/0xJacky/Nginx-UI/internal/modules/hostmode/moduleapi"
	nginxmanagementapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/moduleapi"
	nodescontrollerapi "github.com/0xJacky/Nginx-UI/internal/modules/nodes/moduleapi"
	upgrademodule "github.com/0xJacky/Nginx-UI/internal/modules/upgrade"
	"github.com/0xJacky/Nginx-UI/internal/modules/upgrade/moduleapi"
	usersextmoduleapi "github.com/0xJacky/Nginx-UI/internal/modules/usersext/moduleapi"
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
	_ = installNotifyModule(host)
	_ = installAIModule(host)
	_ = installAuditModule(host)
	_ = installUpgradeModule(host)
	_ = installCertStoreModule(host)
	_ = installDNSModule(host)
	_ = installAcmeModule(host)
	_ = installNginxManagementModule(host)
	_ = installBackupModule(host)
	_ = installHostModeModule(host)
	_ = installUsersExtModule(host)
	_ = installNodesModule(host)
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

func coreConfigPathEnv() map[string]string {
	path := strings.TrimSpace(cSettings.ConfPath)
	if path == "" {
		return nil
	}
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	return map[string]string{"NGINX_UI_CONFIG_PATH": path}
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

// installCertStoreModule installs the cert-store controller artifact. The
// artifact serves the certificate HTTP API from the same app.ini and SQLite
// database as the core, so the installer exports the configuration path and
// reinstalls when it changes. The core keeps the certificate record provider
// (issuance writes through it), the runtime-node fallback handlers and the
// revocation WebSocket, because it talks to a real ACME CA and needs the
// caller gates the controller applies before the upgrade.
//
// The certificate page is rendered by this core, so the ui permission keeps
// the feature authoritative while a runtime node is selected.
func installCertStoreModule(host *coremodules.Host) error {
	const name, entry = "cert-store", "nginx-cert-store-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "files") &&
		state.Env[certstoremoduleapi.ConfigPathEnv] == env[certstoremoduleapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:       hex.EncodeToString(sum[:]),
		Permissions:  []string{"http", "ui"},
		Features:     []string{"certificates"},
		Pages:        []string{"/certificates"},
		Provides:     []string{"certificates"},
		Capabilities: []string{"files"},
		// The certificate store stays on the controller that owns the
		// database; a runtime node only exposes the external executors.
		CapabilityScopes: map[string]string{"files": "local"},
		Env:              env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/certs"},
			{Prefix: "/api/cert_recommendation"},
			{Prefix: "/api/cert_import"},
			{Prefix: "/api/cert_discover_new"},
			{Prefix: "/api/cert_parse_archive"},
			{Prefix: "/api/cert_sync"},
			{Prefix: "/api/self_signed_cert"},
		},
	}, artifact)
	return err
}

// installAcmeModule installs the acme controller artifact. The artifact serves
// the ACME account, DNS credential and DNS provider HTTP API from the same
// app.ini and SQLite database as the core, so the installer exports the
// configuration path and reinstalls when it changes. The core keeps the ACME
// account and DNS credential storage providers (issuance and the runtime-node
// fallback read through them), the runtime-node handlers and the certificate
// issuance WebSocket, because it talks to a real ACME CA.
func installAcmeModule(host *coremodules.Host) error {
	const name, entry = "acme", "nginx-acme-controller-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "dns") &&
		state.Env[acmecontrollerapi.ConfigPathEnv] == env[acmecontrollerapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http"},
		Provides:    []string{"acme"},
		// Issuance needs a DNS provider for DNS-01 and the settings interface
		// for the CA directory; both are provided by this core.
		Capabilities:     []string{"dns", "settings"},
		CapabilityScopes: map[string]string{"dns": "local", "settings": "local"},
		Env:              env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/acme_users"},
			{Prefix: "/api/dns_credentials"},
			{Prefix: "/api/certificate/dns_providers"},
			// The catalog detail route lives under the singular prefix, which
			// the plural entry above does not claim.
			{Prefix: "/api/certificate/dns_provider"},
		},
	}, artifact)
	return err
}

// installDNSModule installs the dns controller artifact. The artifact serves
// the DNS domain, record and DDNS management HTTP API from the same app.ini and
// SQLite database as the core, so the installer exports the configuration path
// and reinstalls when it changes. The core keeps the DNS domain storage
// provider (the DNS-01 challenge actions and the runtime-node fallback read
// through it), the runtime-node handlers and the challenge routes themselves,
// because they dispatch to the selected node's runtime dns-node executor.
//
// The artifact claims the narrower domain and DDNS prefixes only: the runtime
// DNS-01 challenge routes live under /api/dns/challenge and stay core-owned, so
// they must never be dispatched to the artifact.
func installDNSModule(host *coremodules.Host) error {
	const name, entry = "dns", "nginx-dns-controller-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Provides, "dns") &&
		slices.Contains(state.Capabilities, "settings") &&
		state.Env[dnscontrollerapi.ConfigPathEnv] == env[dnscontrollerapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http", "ui", "secrets"},
		Features:    []string{"dns"},
		Pages:       []string{"/dns"},
		Provides:    []string{"dns"},
		Capabilities: []string{
			"settings",
		},
		// The handlers read the local app.ini; none of it can be delegated to
		// another node.
		CapabilityScopes: map[string]string{"settings": "local"},
		Env:              env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			// The runtime DNS-01 challenge routes under /api/dns/challenge are
			// core-owned, so the domain and DDNS prefixes are claimed on their
			// own instead of the whole /api/dns tree.
			{Prefix: "/api/dns/domains"},
			{Prefix: "/api/dns/ddns"},
		},
	}, artifact)
	return err
}

// installNginxManagementModule installs the nginx-management controller
// artifact. The artifact serves the site, stream, snippet, access-list,
// configuration, template, upstream and ingress-read HTTP API from the same
// app.ini and SQLite database as the core, so the installer exports the
// configuration path and reinstalls when it changes.
//
// The core keeps the WebSocket routes (site navigation, HTTPS onboarding and
// upstream availability), the site-navigation reads and the upstream
// availability/socket snapshot that read in-memory core state, the ingress
// apply queue and the public maintenance pages. Those routes are registered
// directly in router/routers.go and survive an artifact uninstall.
func installNginxManagementModule(host *coremodules.Host) error {
	const name, entry = "nginx-management", "nginx-nginx-management-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "files") &&
		state.Env[nginxmanagementapi.ConfigPathEnv] == env[nginxmanagementapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http", "ui"},
		Pages:       []string{"/sites", "/snippets", "/streams", "/access-lists", "/config", "/upstream", "/ingresses"},
		// The file and settings interfaces are the ones the builtin module
		// declared: nginx files belong to the selected node, the settings the
		// handlers read are controller-local.
		Capabilities:     []string{"files", "settings"},
		CapabilityScopes: map[string]string{"files": "node", "settings": "local"},
		Env:              env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/sites"},
			{Prefix: "/api/site_inventory"},
			{Prefix: "/api/node_inventory"},
			{Prefix: "/api/site_navigation"},
			{Prefix: "/api/site_import"},
			{Prefix: "/api/snippet_import"},
			{Prefix: "/api/access_list_import"},
			{Prefix: "/api/stream_import"},
			{Prefix: "/api/certificate_import"},
			{Prefix: "/api/auto_cert"},
			{Prefix: "/api/streams"},
			{Prefix: "/api/snippets"},
			{Prefix: "/api/snippet_sync"},
			{Prefix: "/api/snippet_preview"},
			{Prefix: "/api/snippet_templates"},
			{Prefix: "/api/access_lists"},
			{Prefix: "/api/access_control"},
			{Prefix: "/api/config_base_path"},
			{Prefix: "/api/configs"},
			{Prefix: "/api/config"},
			{Prefix: "/api/config_mkdir"},
			{Prefix: "/api/config_rename"},
			{Prefix: "/api/config_delete"},
			{Prefix: "/api/config_sync_batch"},
			{Prefix: "/api/config_sync_directory"},
			{Prefix: "/api/config_histories"},
			{Prefix: "/api/default_site_template"},
			{Prefix: "/api/templates"},
			{Prefix: "/api/upstream"},
			{Prefix: "/api/upstreams"},
			{Prefix: "/api/ingresses"},
		},
	}, artifact)
	return err
}

// installBackupModule installs the backup controller artifact. The artifact
// serves the backup archive download and the auto-backup configuration HTTP API
// from the same app.ini and SQLite database as the core, so the installer
// exports the configuration path and reinstalls when it changes.
//
// The archive service, the restore code (POST /api/restore and
// POST /api/setup/restore) and the auto-backup cron/runner stay core-owned. A
// restore replaces the application database and files and restarts the process,
// and the cron runner needs the resident scheduler, so neither is claimed here.
// The artifact asks for the secrets permission because it reads and writes the
// S3 credentials stored with an auto-backup configuration.
func installBackupModule(host *coremodules.Host) error {
	const name, entry = "backup", "nginx-backup-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Capabilities, "files") &&
		state.Env[backupmoduleapi.ConfigPathEnv] == env[backupmoduleapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http", "secrets"},
		Provides:    []string{"backup"},
		Pages:       []string{"/backup"},
		// The archive reads the local app.ini, the local SQLite database and
		// the local nginx configuration; none of that can be delegated to a
		// remote node.
		Capabilities:     []string{"files"},
		CapabilityScopes: map[string]string{"files": "local"},
		Env:              env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			// Only the moved routes are claimed. /api/restore and
			// /api/setup/restore stay core-owned.
			{Prefix: "/api/backup"},
			{Prefix: "/api/auto_backup"},
		},
	}, artifact)
	return err
}

// installUsersExtModule installs the users-ext controller artifact. The
// artifact serves the five public OIDC and CASdoor routes from the same app.ini
// and SQLite database as the core, so the installer exports the configuration
// path and reinstalls when it changes. It keeps the hard dependency on
// users-base because an external identity maps onto a local account and the
// artifact reads the user, session and MFA records the builtin owns.
//
// The public login surface belongs to the artifact alone: disabling or removing
// it answers 404, so OIDC and CASdoor sign-in depend on the artifact while
// password sign-in (users-base) keeps working. The routes are public because an
// identity provider redirects the browser back before a session exists, and
// they are controller-local because the state cookie lives on this core.
func installUsersExtModule(host *coremodules.Host) error {
	const name, entry = "users-ext", "nginx-users-ext-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Dependencies, "users-base") &&
		state.Env[usersextmoduleapi.ConfigPathEnv] == env[usersextmoduleapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:       hex.EncodeToString(sum[:]),
		Permissions:  []string{"http"},
		Dependencies: []string{"users-base"},
		Env:          env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/casdoor_uri"},
			{Prefix: "/api/casdoor_callback"},
			{Prefix: "/api/oidc_uri"},
			// GET and POST share the callback prefix.
			{Prefix: "/api/oidc_callback"},
		},
	}, artifact)
	return err
}

// installHostModeModule installs the host-mode controller artifact. The
// artifact serves the host setup wizard HTTP API (SSH key generation, target
// discovery, connection test, verification and host key trust) from the same
// app.ini as the core, so the installer exports the configuration path and
// reinstalls when it changes.
//
// The SSH transport, the setup rendering/verification service, the nginx host
// runner state, the host settings fields and the settings module that saves the
// wizard result stay core-owned. No route must work before the artifact or the
// host exists: the CLI (nginx-ui host-setup) is the pre-host setup path, and the
// wizard only prepares the SSH settings an authenticated operator saves in
// Preference. The artifact does not open the controller database, so it is
// built without CGO.
func installHostModeModule(host *coremodules.Host) error {
	const name, entry = "host-mode", "nginx-host-mode-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Provides, "host-mode") &&
		slices.Contains(state.Capabilities, "files") &&
		state.Env[hostmodemoduleapi.ConfigPathEnv] == env[hostmodemoduleapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http", "secrets"},
		Provides:    []string{"host-mode"},
		Pages:       []string{"/preference/nginx-host-setup"},
		// The wizard reads and writes the local SSH material and the local
		// settings; the SSH target belongs to this core, not to a remote node.
		Capabilities:     []string{"files"},
		CapabilityScopes: map[string]string{"files": "local"},
		Env:              env,
		LegacyRoutes:     []agentapi.ModuleLegacyRoute{{Prefix: "/api/host/setup"}},
	}, artifact)
	return err
}

// installNodesModule installs the nodes controller artifact. The artifact
// serves the node and namespace management HTTP API from the same app.ini and
// SQLite database as the core, so the installer exports the configuration path
// and reinstalls when it changes.
//
// The enabled-node WebSocket (GET /api/nodes/enabled) stays core-owned: it
// pushes the core's in-process analytic node map and must keep working when the
// artifact is disabled or removed. Node transport, request authentication, the
// credential crypto helpers and the analytic status poller stay in the core.
//
// The artifact claims the HTTP surface only. The core-owned GET /api/node node
// card is not claimed, so the pair upgrade and controller credential prefixes
// are listed instead of the whole /api/node tree. The enabled-node WebSocket is
// not claimed either, and the artifact serves no WebSocket route yet: the
// websocket permission keeps the builtin contract the legacy node UI expects.
func installNodesModule(host *coremodules.Host) error {
	const name, entry = "nodes", "nginx-nodes-module"
	artifact, err := os.ReadFile(filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, entry))
	if err != nil {
		return err
	}
	env := coreConfigPathEnv()
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled &&
		slices.Contains(state.Provides, "nodes") &&
		slices.Contains(state.Capabilities, "files") &&
		state.Env[nodescontrollerapi.ConfigPathEnv] == env[nodescontrollerapi.ConfigPathEnv] {
		return nil
	}
	sum := sha256.Sum256(artifact)
	_, err = host.InstallArtifact(context.Background(), agentapi.ModuleManifest{
		Name: name, Version: "1.0.0", APIVersion: "action.v1", Runtime: "worker",
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Entry: entry,
		SHA256:      hex.EncodeToString(sum[:]),
		Permissions: []string{"http", "websocket", "secrets"},
		Pages:       []string{"/nodes", "/namespaces"},
		Provides:    []string{"nodes"},
		// Node and namespace records belong to the controller that owns the
		// database; a runtime node only exposes the transport endpoints.
		Capabilities:     []string{"files", "certificates"},
		CapabilityScopes: map[string]string{"files": "local", "certificates": "local"},
		Env:              env,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{
			{Prefix: "/api/nodes"},
			// The core keeps the node card at GET /api/node, so the two
			// node-authenticated subtrees are claimed on their own.
			{Prefix: "/api/node/pair"},
			{Prefix: "/api/node/credentials"},
			{Prefix: "/api/node_inventory_summary"},
			{Prefix: "/api/namespaces"},
			// The replication receiver posts to the singular prefix.
			{Prefix: "/api/namespace"},
		},
	}, artifact)
	return err
}
