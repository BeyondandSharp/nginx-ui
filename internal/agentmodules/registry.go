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
	Routes       []agentapi.ModuleRoute       `json:"routes,omitempty"`
	LegacyRoutes []agentapi.ModuleLegacyRoute `json:"legacy_routes,omitempty"`
	Menu         []agentapi.ModuleMenu        `json:"menu,omitempty"`
	Settings     []agentapi.ModuleSetting     `json:"settings,omitempty"`
	Permissions  []string                     `json:"permissions,omitempty"`
	Features     []string                     `json:"features,omitempty"`
	Dependencies []string                     `json:"dependencies,omitempty"`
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
	controlSpec.Name:   "Nginx test and reload actions for the runtime node.",
	filesSpec.Name:     "Allowlisted runtime file read, stat and directory listing.",
	applySpec.Name:     "Transactional runtime file writes with nginx test/reload.",
	terminalSpec.Name:  "Interactive node PTY exposed over the module WebSocket.",
}

func specs() []moduleSpec {
	return []moduleSpec{collectorSpec, logSpec, terminalSpec, dnsSpec, acmeSpec, rebootSpec, selfcheckSpec, controlSpec, filesSpec, applySpec}
}

// List returns the state of every module the controller knows how to manage.
func List(ctx context.Context, client *agentclient.Client) []ModuleInfo {
	info, _ := client.Info(ctx)
	result := make([]ModuleInfo, 0, len(specs()))
	for _, spec := range specs() {
		item := ModuleInfo{
			Name: spec.Name, Version: spec.Version,
			Description:  moduleDescriptions[spec.Name],
			Features:     spec.Features,
			Dependencies: spec.Dependencies,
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
		item.Kind = state.Kind
		item.Runtime = state.Runtime
		item.Routes = state.Routes
		item.LegacyRoutes = state.LegacyRoutes
		item.Menu = state.Menu
		item.Settings = state.Settings
		item.Permissions = state.Permissions
		item.Health = state.Health
		item.Dependencies = state.Dependencies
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
	for _, dependency := range spec.Dependencies {
		var depSpec *moduleSpec
		for i := range specs() {
			if specs()[i].Name == dependency {
				candidate := specs()[i]
				depSpec = &candidate
				break
			}
		}
		if depSpec == nil {
			return nil, fmt.Errorf("module %q depends on unknown module %q", name, dependency)
		}
		if _, err := ensureSpec(ctx, node, client, *depSpec); err != nil {
			return nil, err
		}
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
