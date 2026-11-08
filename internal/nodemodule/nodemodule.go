// Package nodemodule dispatches a capability action to the module that owns it,
// whether the core hosts the module itself or the request targets another
// node. Callers stop branching on the node kind; the node kind only decides how
// the action reaches the module.
package nodemodule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// Module is the neutral view of one module on a node. Local and remote
// modules are mapped to this shape so the platform layer never branches on the
// node kind.
type Module struct {
	Scope        string
	Name         string
	Version      string
	Description  string
	Installed    bool
	Enabled      bool
	Active       bool
	Kind         string
	Runtime      string
	Builtin      bool
	Mandatory    bool
	Routes       []agentapi.ModuleRoute
	LegacyRoutes []agentapi.ModuleLegacyRoute
	Menu         []agentapi.ModuleMenu
	Permissions  []string
	Features     []string
	Dependencies []string
	Provides     []string
	Capabilities []string
	Pages        []string
	Settings     []agentapi.ModuleSetting
	Health       string
	Error        string
	Size         int64
}

// List returns the modules of the selected node in one shape.
func List(ctx context.Context, node *model.Node, client *agentclient.Client) ([]Module, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return nil, errors.New("local module host is not available")
		}
		return localRunner.Modules(), nil
	}
	items := agentmodules.List(ctx, client)
	modules := make([]Module, 0, len(items))
	for _, item := range items {
		modules = append(modules, Module{
			Scope: "node", Name: item.Name, Version: item.Version, Description: item.Description,
			Installed: item.Installed, Enabled: item.Enabled, Active: item.Active,
			Kind: item.Kind, Runtime: item.Runtime, Builtin: item.Builtin,
			Mandatory: item.Mandatory, Routes: item.Routes,
			LegacyRoutes: item.LegacyRoutes, Menu: item.Menu, Permissions: item.Permissions,
			Features: item.Features, Dependencies: item.Dependencies,
			Provides: item.Provides, Capabilities: item.Capabilities, Settings: item.Settings,
			Health: item.Health, Error: item.Error, Size: item.Size,
		})
	}
	return modules, nil
}

// LocalRunner runs modules hosted by this core.
type LocalRunner interface {
	Modules() []Module
	Ensure(ctx context.Context, name string) error
	Run(ctx context.Context, name, action string, params map[string]any) ([]byte, error)
	Permission(name, permission string) bool
	Status(name string) (agentapi.ModuleState, bool)
	Settings(name string) (agentapi.ModuleSettingsPayload, bool)
	SaveSettings(name string, values map[string]string) error
	SetEnabled(ctx context.Context, name string, enabled bool) error
	RestartWorker(name string)
	Rollback(name string) (agentapi.ModuleState, error)
	Uninstall(name string) error
}

var localRunner LocalRunner

// SetLocal installs the runner for modules hosted by this core.
func SetLocal(runner LocalRunner) {
	localRunner = runner
}

// Target resolves the node and client for a request. A local request returns a
// nil node and a nil client, which is the only difference the dispatcher makes
// between the two cases.
func Target(c *gin.Context) (*model.Node, *agentclient.Client, error) {
	if !nodecontext.IsRuntime(c) {
		return nil, nil, nil
	}
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil, nil, errors.New("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil, nil, err
	}
	return node, client, nil
}

// IsRemote reports whether the request targets another core.
func IsRemote(node *model.Node) bool {
	return node != nil && node.Kind == model.NodeKindRuntime
}

// Ensure installs or activates the module on the selected node. A module that
// is already installed, including a third-party one the core does not bundle,
// is used as-is.
func Ensure(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error {
	if !IsRemote(node) {
		if localRunner == nil {
			return errors.New("local module host is not available")
		}
		return localRunner.Ensure(ctx, name)
	}
	state, err := client.ModuleStatusNamed(ctx, name)
	if err == nil && state.Installed {
		return nil
	}
	_, err = agentmodules.EnsureByName(ctx, node, client, name)
	return err
}

// Status returns the module state on the selected node.
func Status(ctx context.Context, node *model.Node, client *agentclient.Client, name string) (agentapi.ModuleState, bool) {
	if !IsRemote(node) {
		if localRunner == nil {
			return agentapi.ModuleState{}, false
		}
		return localRunner.Status(name)
	}
	state, err := client.ModuleStatusNamed(ctx, name)
	if err != nil {
		return agentapi.ModuleState{}, false
	}
	return *state, state.Installed
}

// Uninstall removes a module and its files from the selected node without
// touching its dependents.
func Uninstall(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error {
	_, err := UninstallWith(ctx, node, client, name, false)
	return err
}

// UninstallWith removes a module. With cascade, enabled dependents are removed
// first, deepest first. The returned names are the removed modules, dependents
// first; a remote host reports only the target state, so the list may be empty.
func UninstallWith(ctx context.Context, node *model.Node, client *agentclient.Client, name string, cascade bool) ([]string, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return nil, errors.New("local module host is not available")
		}
		if !cascade {
			if err := localRunner.Uninstall(name); err != nil {
				return nil, err
			}
			return []string{name}, nil
		}
		uninstaller, ok := localRunner.(CascadeUninstaller)
		if !ok {
			return nil, errors.New("cascade uninstall is not supported by the local module host")
		}
		return uninstaller.UninstallCascade(name)
	}
	if _, err := client.UninstallModule(ctx, name, cascade); err != nil {
		return nil, err
	}
	return nil, nil
}

// CascadeUninstaller is implemented by a local runner that can remove a module
// together with its enabled dependents.
type CascadeUninstaller interface {
	UninstallCascade(name string) ([]string, error)
}

// RestartWorker stops a module worker so the next action starts a fresh one.
func RestartWorker(ctx context.Context, node *model.Node, client *agentclient.Client, name string) (agentapi.ModuleState, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return agentapi.ModuleState{}, errors.New("local module host is not available")
		}
		localRunner.RestartWorker(name)
		state, ok := localRunner.Status(name)
		if !ok {
			return agentapi.ModuleState{}, errors.New("module not found")
		}
		return state, nil
	}
	state, err := client.RestartModuleWorker(ctx, name)
	if err != nil {
		return agentapi.ModuleState{}, err
	}
	return *state, nil
}

// Rollback activates the newest retained module version.
func Rollback(ctx context.Context, node *model.Node, client *agentclient.Client, name string) (agentapi.ModuleState, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return agentapi.ModuleState{}, errors.New("local module host is not available")
		}
		return localRunner.Rollback(name)
	}
	state, err := client.RollbackModule(ctx, name)
	if err != nil {
		return agentapi.ModuleState{}, err
	}
	return *state, nil
}

// SetEnabled installs or enables a module on the selected node.
func SetEnabled(ctx context.Context, node *model.Node, client *agentclient.Client, name string, enabled bool) error {
	if !IsRemote(node) {
		if localRunner == nil {
			return errors.New("local module host is not available")
		}
		return localRunner.SetEnabled(ctx, name, enabled)
	}
	_, err := agentmodules.SetEnabled(ctx, node, client, name, enabled)
	return err
}

// Settings returns the settings schema and effective values of a module.
func Settings(ctx context.Context, node *model.Node, client *agentclient.Client, name string) (agentapi.ModuleSettingsPayload, bool, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return agentapi.ModuleSettingsPayload{}, false, errors.New("local module host is not available")
		}
		payload, ok := localRunner.Settings(name)
		return payload, ok, nil
	}
	payload, err := client.ModuleSettings(ctx, name)
	if err != nil {
		return agentapi.ModuleSettingsPayload{}, false, err
	}
	return *payload, true, nil
}

// SaveSettings validates and persists module settings on the selected node.
func SaveSettings(ctx context.Context, node *model.Node, client *agentclient.Client, name string, values map[string]string) (agentapi.ModuleSettingsPayload, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return agentapi.ModuleSettingsPayload{}, errors.New("local module host is not available")
		}
		if err := localRunner.SaveSettings(name, values); err != nil {
			return agentapi.ModuleSettingsPayload{}, err
		}
		payload, ok := localRunner.Settings(name)
		if !ok {
			return agentapi.ModuleSettingsPayload{}, errors.New("module not found")
		}
		return payload, nil
	}
	payload, err := client.SaveModuleSettings(ctx, name, values)
	if err != nil {
		return agentapi.ModuleSettingsPayload{}, err
	}
	return *payload, nil
}

// Permission reports whether the module allows an operation on the selected
// node. A module without a permission list keeps the legacy access.
func Permission(ctx context.Context, node *model.Node, client *agentclient.Client, name, permission string) (bool, error) {
	if !IsRemote(node) {
		if localRunner == nil {
			return false, errors.New("local module host is not available")
		}
		return localRunner.Permission(name, permission), nil
	}
	state, err := client.ModuleStatusNamed(ctx, name)
	if err != nil {
		return false, err
	}
	if !state.Enabled || !state.Active {
		return false, nil
	}
	if len(state.Permissions) == 0 {
		return true, nil
	}
	for _, allowed := range state.Permissions {
		if allowed == permission || allowed == "*" {
			return true, nil
		}
	}
	return false, nil
}

// Options tune one module call.
type Options struct {
	// Sensitive actions carry credentials or account material and are audited.
	Sensitive bool
}

// Run executes one action on the module of the selected node.
func Run(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	return RunWith(ctx, node, client, name, action, params, Options{})
}

// RunWith executes one action with explicit options. A local module is checked
// against its declared permissions here; a remote node enforces the same rule
// on arrival, so the core does not pay a second round trip for it.
func RunWith(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any, opts Options) ([]byte, error) {
	if opts.Sensitive {
		moduleaudit.Record(name, action)
	}
	if !IsRemote(node) {
		if localRunner == nil {
			return nil, errors.New("local module host is not available")
		}
		permission := "action"
		if action == "http" {
			permission = "http"
		}
		if !localRunner.Permission(name, permission) {
			return nil, fmt.Errorf("module %q lacks the %s permission", name, permission)
		}
		if opts.Sensitive && !localRunner.Permission(name, "secrets") {
			return nil, fmt.Errorf("module %q lacks the secrets permission", name)
		}
		return localRunner.Run(ctx, name, action, params)
	}
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{
		Module: name, Action: action, Params: params, Sensitive: opts.Sensitive,
	})
}

// RunInto ensures the module, runs the action and decodes its JSON response.
func RunInto(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any, out any) error {
	return RunIntoWith(ctx, node, client, name, action, params, Options{}, out)
}

// RunIntoWith is RunInto with explicit options.
func RunIntoWith(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any, opts Options, out any) error {
	if err := Ensure(ctx, node, client, name); err != nil {
		return err
	}
	raw, err := RunWith(ctx, node, client, name, action, params, opts)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
