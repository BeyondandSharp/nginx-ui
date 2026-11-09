package plugins

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// controllerArtifactSpec describes one controller artifact for the module
// manager's available list. The installer remains the source of truth for the
// manifest; this table only lets the manager show an artifact before it is
// installed and route a re-install request to the right installer.
type controllerArtifactSpec struct {
	Name     string
	Entry    string
	Artifact string
	Version  string
	Features []string
	Pages    []string
}

var controllerArtifactSpecs = []controllerArtifactSpec{
	{Name: "license", Entry: "nginx-license-module", Artifact: "nginx-license-module", Version: "1.0.0"},
	{Name: "geoip", Entry: "nginx-geoip-module", Artifact: "nginx-geoip-module", Version: "1.0.0"},
	{Name: "notify", Entry: "nginx-notify-module", Artifact: "nginx-notify-module", Version: "1.0.0",
		Pages: []string{"/notifications"}},
	{Name: "metrics-display", Entry: "nginx-metrics-display-module", Artifact: "nginx-metrics-display-module", Version: "1.0.0",
		Features: []string{"dashboard"}, Pages: []string{"/dashboard"}},
	{Name: "audit", Entry: "nginx-audit-module", Artifact: "nginx-audit-module", Version: "1.0.0"},
	{Name: "ai", Entry: "nginx-ai-module", Artifact: "nginx-ai-module", Version: "1.0.0"},
	{Name: "selfcheck", Entry: "nginx-selfcheck-controller-module", Artifact: "nginx-selfcheck-controller-module", Version: "1.0.0",
		Features: []string{"selfcheck"}, Pages: []string{"/system/self_check"}},
	{Name: "terminal", Entry: "nginx-terminal-controller-module", Artifact: "nginx-terminal-controller-module", Version: "1.0.0",
		Features: []string{"terminal"}, Pages: []string{"/terminal"}},
	{Name: "upgrade", Entry: "nginx-upgrade-module", Artifact: "nginx-upgrade-module", Version: "1.0.0",
		Pages: []string{"/system/upgrade"}},
	{Name: "cert-store", Entry: "nginx-cert-store-module", Artifact: "nginx-cert-store-module", Version: "1.0.0",
		Features: []string{"certificates"}, Pages: []string{"/certificates"}},
	// The dns artifact owns the domain, record and DDNS API. The DNS-01
	// challenge actions and the runtime-node fallback stay core-owned.
	{Name: "dns", Entry: "nginx-dns-controller-module", Artifact: "nginx-dns-controller-module", Version: "1.0.0",
		Features: []string{"dns"}, Pages: []string{"/dns"}},
	{Name: "acme", Entry: "nginx-acme-controller-module", Artifact: "nginx-acme-controller-module", Version: "1.0.0"},
	{Name: "nginx-management", Entry: "nginx-nginx-management-module", Artifact: "nginx-nginx-management-module", Version: "1.0.0",
		Pages: []string{"/sites", "/snippets", "/streams", "/access-lists", "/config", "/upstream", "/ingresses"}},
	// The log-store artifact renders no page of its own: the /nginx_log page,
	// its feature flag, the public geo boundary route and the log streaming
	// WebSocket belong to the built-in log-management module.
	{Name: "log-store", Entry: "nginx-log-store-module", Artifact: "nginx-log-store-module", Version: "1.0.0"},
	// The backup artifact serves the archive download and the auto-backup
	// configuration API. Restore and the auto-backup cron runner stay
	// core-owned, so the page belongs to the artifact while the feature does
	// not.
	{Name: "backup", Entry: "nginx-backup-module", Artifact: "nginx-backup-module", Version: "1.0.0",
		Pages: []string{"/backup"}},
	// The host-mode artifact owns the host setup wizard API; the SSH transport
	// and the settings that save its result stay in the core.
	{Name: "host-mode", Entry: "nginx-host-mode-module", Artifact: "nginx-host-mode-module", Version: "1.0.0",
		Pages: []string{"/preference/nginx-host-setup"}},
	// The users-ext artifact owns the public OIDC and CASdoor routes. It renders
	// no page of its own and keeps the hard dependency on the users-base
	// builtin, which stays compiled into the core.
	{Name: "users-ext", Entry: "nginx-users-ext-module", Artifact: "nginx-users-ext-module", Version: "1.0.0"},
	// The nodes artifact owns the node and namespace management HTTP API. The
	// enabled-node WebSocket, node transport, credential crypto and the
	// analytic status poller stay core-owned.
	{Name: "nodes", Entry: "nginx-nodes-module", Artifact: "nginx-nodes-module", Version: "1.0.0",
		Pages: []string{"/nodes", "/namespaces"}},
}

// controllerArtifactMu serializes re-installs triggered by the module manager.
var controllerArtifactMu sync.Mutex

func controllerSpecByName(name string) (controllerArtifactSpec, bool) {
	for _, spec := range controllerArtifactSpecs {
		if spec.Name == name {
			return spec, true
		}
	}
	return controllerArtifactSpec{}, false
}

// IsControllerArtifact reports whether name belongs to an artifact installed by
// EnsureBundledControllerModules.
func IsControllerArtifact(name string) bool {
	_, ok := controllerSpecByName(name)
	return ok
}

// ControllerArtifactModules returns the controller artifact catalog annotated
// with install state. The module manager appends uninstalled entries so an
// artifact removed from the manager can be installed again.
func ControllerArtifactModules() []BundledModule {
	host, _ := getHost()
	modules := make([]BundledModule, 0, len(controllerArtifactSpecs))
	for _, spec := range controllerArtifactSpecs {
		item := BundledModule{
			Name: spec.Name, Version: spec.Version, Entry: spec.Entry,
			Artifact: spec.Artifact, Features: spec.Features, Pages: spec.Pages,
		}
		artifactPath := filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, spec.Artifact)
		if info, err := os.Stat(artifactPath); err == nil && !info.IsDir() {
			item.Available = true
			item.Size = info.Size()
		}
		if host != nil {
			if state, ok := host.Status(spec.Name); ok {
				item.Installed = true
				item.Enabled = state.Enabled
				item.Health = state.Health
				if state.Version != "" {
					item.Version = state.Version
				}
			}
		}
		modules = append(modules, item)
	}
	return modules
}

// ensureControllerArtifact installs one controller artifact from the bundled
// modules directory. It is the re-install path behind the module manager's
// Install button after a real uninstall.
func ensureControllerArtifact(name string) error {
	spec, ok := controllerSpecByName(name)
	if !ok {
		return nil
	}
	controllerArtifactMu.Lock()
	defer controllerArtifactMu.Unlock()
	host, err := getHost()
	if err != nil {
		return err
	}
	// A healthy installed module is already the desired state. A daemon that
	// has stopped reports installed+enabled too, so health decides whether the
	// reinstall is a real retry: the daemon runtime documents that the next
	// enable or reinstall starts a fresh process.
	if state, ok := host.Status(name); ok && state.Installed && state.Enabled && state.Health == "healthy" {
		return nil
	}
	artifactPath := filepath.Join(modulesDir(), runtime.GOOS+"-"+runtime.GOARCH, spec.Artifact)
	if _, err := os.Stat(artifactPath); err != nil {
		return err
	}
	return installControllerArtifact(host, name)
}

func installControllerArtifact(host *coremodules.Host, name string) error {
	switch name {
	case "license":
		return installLicenseModule(host)
	case "geoip":
		return installGeoIPModule(host)
	case "notify":
		return installNotifyModule(host)
	case "metrics-display":
		return installMetricsDisplayModule(host)
	case "audit":
		return installAuditModule(host)
	case "ai":
		return installAIModule(host)
	case "selfcheck":
		return installSelfcheckModule(host)
	case "terminal":
		return installTerminalModule(host)
	case "upgrade":
		return installUpgradeModule(host)
	case "cert-store":
		return installCertStoreModule(host)
	case "dns":
		return installDNSModule(host)
	case "acme":
		return installAcmeModule(host)
	case "nginx-management":
		return installNginxManagementModule(host)
	case "log-store":
		return installLogStoreModule(host)
	case "backup":
		return installBackupModule(host)
	case "host-mode":
		return installHostModeModule(host)
	case "users-ext":
		return installUsersExtModule(host)
	case "nodes":
		return installNodesModule(host)
	default:
		return nil
	}
}
