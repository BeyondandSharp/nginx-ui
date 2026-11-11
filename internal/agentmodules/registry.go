package agentmodules

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
)

// ModuleInfo is one runtime module shown by the controller module manager.
type ModuleInfo struct {
	Name         string                       `json:"name"`
	Version      string                       `json:"version"`
	Description  string                       `json:"description"`
	Installed    bool                         `json:"installed"`
	Enabled      bool                         `json:"enabled"`
	Active       bool                         `json:"active"`
	InstalledAt  string                       `json:"installed_at,omitempty"`
	Size         int64                        `json:"size"`
	Kind         string                       `json:"kind,omitempty"`
	Runtime      string                       `json:"runtime,omitempty"`
	Builtin      bool                         `json:"builtin,omitempty"`
	Mandatory    bool                         `json:"mandatory,omitempty"`
	Routes       []agentapi.ModuleRoute       `json:"routes,omitempty"`
	LegacyRoutes []agentapi.ModuleLegacyRoute `json:"legacy_routes,omitempty"`
	Menu         []agentapi.ModuleMenu        `json:"menu,omitempty"`
	Settings     []agentapi.ModuleSetting     `json:"settings,omitempty"`
	Permissions  []string                     `json:"permissions,omitempty"`
	Features     []string                     `json:"features,omitempty"`
	Dependencies []string                     `json:"dependencies,omitempty"`
	Provides     []string                     `json:"provides,omitempty"`
	Capabilities []string                     `json:"capabilities,omitempty"`
	Health       string                       `json:"health,omitempty"`
	Error        string                       `json:"error,omitempty"`
}

var moduleDescriptions = map[string]string{
	collectorSpec.Name: "Server, CPU, memory, network, disk, stub_status and proxy target collector.",
	logSpec.Name:       "Raw nginx access/error log reader for controller-side parsing and analysis.",
	dnsSpec.Name:       "DNS resolution and ACME TXT propagation checks on the runtime node.",
	acmeSpec.Name:      "ACME certificate ordering, HTTP-01/DNS-01 challenges and certificate writing.",
	rebootSpec.Name:    "Host reboot action for the runtime node.",
	selfcheckSpec.Name: "Runtime node self-check task set.",
	filesSpec.Name:     "Allowlisted file reads and transactional writes with nginx test/reload.",
	terminalSpec.Name:  "Interactive node PTY exposed over the module WebSocket.",

	nginxManagementNodeSpec.Name: "nginx-management record and file surface executed on the node database.",
	certStoreNodeSpec.Name:       "Certificate records, files, material and renewal planning executed on the node database.",
}

// nginxManagementNodeSpec is the node-side owner of the nginx-management
// records and files. It runs as a worker: the controller seeds the node
// database with db.seed and then forwards each HTTP request through the http
// action, so the module never claims a controller HTTP prefix.
var nginxManagementNodeSpec = moduleSpec{
	Runtime: "worker", Name: "nginx-management-node", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "nginx-management-node-module", Artifact: "nginx-management-node-module",
	Permissions: []string{"action", "http"}, Provides: []string{"nginx-management"},
}

// certStoreNodeSpec is the node-side owner of certificate records, files,
// material and renewal planning. The controller still keeps ACME accounts and
// DNS credentials and will hand a scoped capability to a renewal action; the
// module is not wired to controller routes yet.
var certStoreNodeSpec = moduleSpec{
	Runtime: "worker", Name: "cert-store-node", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "nginx-cert-store-node-module", Artifact: "nginx-cert-store-node-module",
	Permissions: []string{"action"}, Provides: []string{"certificates"},
}

func specs() []moduleSpec {
	return []moduleSpec{collectorSpec, logSpec, logIndexSpec, metricsHistorySpec, backupNodeSpec, agentUpgradeSpec, geoliteSpec, logrotateSpec, terminalSpec, dnsSpec, acmeSpec, rebootSpec, selfcheckSpec, filesSpec, nginxManagementNodeSpec, certStoreNodeSpec}
}

// List returns the state of every module the controller knows how to manage.
func List(ctx context.Context, client *agentclient.Client) []ModuleInfo {
	info, err := client.Info(ctx)
	if err != nil || info == nil {
		// Keep the list renderable when the node is unreachable or the request
		// context was canceled; each module reports its own status error below.
		info = &agentapi.Info{}
	}
	result := make([]ModuleInfo, 0, len(specs()))
	for _, spec := range specs() {
		item := ModuleInfo{
			Name: spec.Name, Version: spec.Version,
			Description:  moduleDescriptions[spec.Name],
			Runtime:      spec.Runtime,
			Features:     spec.Features,
			Dependencies: spec.Dependencies,
			Provides:     spec.Provides,
			Capabilities: spec.Capabilities,
			Permissions:  spec.Permissions,
			Routes:       spec.Routes,
			LegacyRoutes: spec.LegacyRoutes,
			Menu:         spec.Menu,
			Settings:     spec.Settings,
			Size:         artifactSize(info.GOOS, info.GOARCH, spec.Artifact),
		}
		state, err := client.ModuleStatusNamed(ctx, spec.Name)
		if err != nil {
			item.Error = err.Error()
			result = append(result, item)
			continue
		}
		item.Installed = state.Installed
		item.Enabled = state.Enabled
		item.Active = state.Active
		if state.Kind != "" {
			item.Kind = state.Kind
		}
		if state.Runtime != "" {
			item.Runtime = state.Runtime
		}
		item.Builtin = state.Builtin
		item.Mandatory = state.Mandatory
		if len(state.Routes) > 0 {
			item.Routes = state.Routes
		}
		if len(state.LegacyRoutes) > 0 {
			item.LegacyRoutes = state.LegacyRoutes
		}
		if len(state.Menu) > 0 {
			item.Menu = state.Menu
		}
		if len(state.Settings) > 0 {
			item.Settings = state.Settings
		}
		if len(state.Permissions) > 0 {
			item.Permissions = state.Permissions
		}
		if len(state.Provides) > 0 {
			item.Provides = state.Provides
		}
		if len(state.Capabilities) > 0 {
			item.Capabilities = state.Capabilities
		}
		item.Health = state.Health
		if len(state.Dependencies) > 0 {
			item.Dependencies = state.Dependencies
		}
		if state.Version != "" {
			item.Version = state.Version
		}
		if len(state.Features) > 0 {
			item.Features = state.Features
		}
		if state.InstalledAt != nil {
			item.InstalledAt = state.InstalledAt.UTC().Format(time.RFC3339)
		}
		result = append(result, item)
	}
	return result
}

// SetEnabled installs or removes one managed module.
func SetEnabled(ctx context.Context, node *model.Node, client *agentclient.Client, name string, enabled bool) (*ModuleInfo, error) {
	var spec *moduleSpec
	for i := range specs() {
		if specs()[i].Name == name {
			candidate := specs()[i]
			spec = &candidate
			break
		}
	}
	if spec == nil {
		return nil, fmt.Errorf("unknown module %q", name)
	}
	if !enabled {
		if _, err := client.DisableModule(ctx, name); err != nil {
			return nil, err
		}
		return &ModuleInfo{Name: name, Version: spec.Version, Description: moduleDescriptions[name], Enabled: false}, nil
	}
	if _, err := ensureSpec(ctx, node, client, *spec); err != nil {
		return nil, err
	}
	state, err := client.ModuleStatusNamed(ctx, name)
	if err != nil {
		return nil, err
	}
	if state.Name != name {
		return nil, errors.New("agent installed a different module")
	}
	info, _ := client.Info(ctx)
	return &ModuleInfo{
		Name: name, Version: state.Version, Description: moduleDescriptions[name], Features: spec.Features,
		Enabled: state.Enabled, Active: state.Active,
		InstalledAt: installedAtString(state.InstalledAt),
		Size:        artifactSize(info.GOOS, info.GOARCH, spec.Artifact),
	}, nil
}

func artifactSize(goos, goarch, artifact string) int64 {
	path, err := artifactPath(goos, goarch, artifact)
	if err != nil {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func installedAtString(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}
