package plugins

import (
	"context"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
)

// Modules lists the modules this core hosts in the neutral shape.
func (localRunner) Modules() []nodemodule.Module {
	h, err := getHost()
	if err != nil {
		return nil
	}
	states := h.List()
	modules := make([]nodemodule.Module, 0, len(states))
	for _, state := range states {
		modules = append(modules, nodemodule.Module{
			Scope: "local", Name: state.Name, Version: state.Version, Description: state.Description,
			Installed: state.Installed, Enabled: state.Enabled, Active: state.Active,
			Kind: state.Kind, Runtime: state.Runtime, Builtin: state.Builtin,
			Mandatory: state.Mandatory, Routes: state.Routes,
			LegacyRoutes: state.LegacyRoutes, Menu: state.Menu, Permissions: state.Permissions,
			Features: state.Features, Dependencies: state.Dependencies,
			Provides: state.Provides, Capabilities: state.Capabilities,
			Pages: state.Pages, Settings: state.Settings,
			Health: state.Health,
		})
	}
	return modules
}

// localRunner adapts the controller-local module host to the nodemodule
// dispatcher, so a handler can run one action against either node kind.
type localRunner struct{}

func (localRunner) Ensure(ctx context.Context, name string) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	// A module installed by a third party is not part of the bundled specs and
	// must not be replaced by ensureLocalModule.
	if state, ok := h.Status(name); ok {
		if state.Builtin && (!state.Installed || !state.Enabled) {
			return h.SetEnabled(name, true)
		}
	} else if err := ensureLocalModule(ctx, name); err != nil {
		return err
	}
	spec, ok := localModuleSpecByName(name)
	if !ok {
		return nil
	}
	for _, dependency := range spec.Dependencies {
		if err := ensureLocalModule(ctx, dependency); err != nil {
			return fmt.Errorf("module %q depends on %q: %w", name, dependency, err)
		}
	}
	return nil
}

func (localRunner) Permission(name, permission string) bool {
	h, err := getHost()
	if err != nil {
		return false
	}
	return h.Permission(name, permission)
}

func (localRunner) Status(name string) (agentapi.ModuleState, bool) {
	h, err := getHost()
	if err != nil {
		return agentapi.ModuleState{}, false
	}
	return h.Status(name)
}

func (localRunner) Settings(name string) (agentapi.ModuleSettingsPayload, bool) {
	h, err := getHost()
	if err != nil {
		return agentapi.ModuleSettingsPayload{}, false
	}
	settings, values, ok := h.ModuleSettings(name)
	return agentapi.ModuleSettingsPayload{Settings: settings, Values: values}, ok
}

func (localRunner) SaveSettings(name string, values map[string]string) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	return h.SetModuleSettings(name, values)
}

func (localRunner) Uninstall(name string) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	return h.Disable(name)
}

// UninstallCascade removes a module together with its enabled dependents.
func (localRunner) UninstallCascade(name string) ([]string, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	return h.Uninstall(name, true)
}

func (localRunner) RestartWorker(name string) {
	h, err := getHost()
	if err != nil {
		return
	}
	h.RestartWorker(name)
}

func (localRunner) Rollback(name string) (agentapi.ModuleState, error) {
	h, err := getHost()
	if err != nil {
		return agentapi.ModuleState{}, err
	}
	return h.Rollback(name)
}

func (localRunner) SetEnabled(ctx context.Context, name string, enabled bool) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	if _, ok := h.Status(name); !ok {
		if !enabled {
			return nil
		}
		if err := ensureLocalModule(ctx, name); err != nil {
			return err
		}
	}
	return h.SetEnabled(name, enabled)
}

func (localRunner) Run(ctx context.Context, name, action string, params map[string]any) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	return h.RunAction(ctx, name, action, params)
}

// RunActionStream serves one streaming HTTP action from the controller-local
// module host. The dispatcher already resolved the module and checked its
// permission; the host re-checks the http grant so a caller cannot bypass it.
func RunActionStream(
	ctx context.Context, name, action string, params map[string]any,
	onStart func(agentapi.ModuleStreamStart) error, onChunk func([]byte) error,
) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if !h.Permission(name, "http") {
		return nil, fmt.Errorf("module %q lacks the http permission", name)
	}
	return h.RunActionStream(ctx, name, action, params, onStart, onChunk)
}
