package plugins

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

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
	if _, ok := h.Status(name); ok {
		return nil
	}
	return ensureLocalModule(ctx, name)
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
