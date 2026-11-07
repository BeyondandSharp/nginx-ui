package modules

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
)

// emptyRunner is a local module host with no modules, for tests that only need
// the dispatcher to answer.
type emptyRunner struct{}

func (emptyRunner) Uninstall(string) error { return nil }
func (emptyRunner) UninstallCascade(name string) ([]string, error) {
	return []string{name}, nil
}
func (emptyRunner) Modules() []nodemodule.Module         { return nil }
func (emptyRunner) Ensure(context.Context, string) error { return nil }
func (emptyRunner) Run(context.Context, string, string, map[string]any) ([]byte, error) {
	return nil, nil
}
func (emptyRunner) Permission(string, string) bool { return true }
func (emptyRunner) Status(name string) (agentapi.ModuleState, bool) {
	return agentapi.ModuleState{}, false
}
func (emptyRunner) Settings(string) (agentapi.ModuleSettingsPayload, bool) {
	return agentapi.ModuleSettingsPayload{}, false
}
func (emptyRunner) SaveSettings(string, map[string]string) error   { return nil }
func (emptyRunner) SetEnabled(context.Context, string, bool) error { return nil }
func (emptyRunner) RestartWorker(string)                           {}
func (emptyRunner) Rollback(name string) (agentapi.ModuleState, error) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, nil
}
