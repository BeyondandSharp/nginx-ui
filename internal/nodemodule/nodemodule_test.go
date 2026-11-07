package nodemodule

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

type fakeRunner struct {
	ensured []string
	action  string
	payload []byte
	allow   bool
	modules []Module
}

func (f *fakeRunner) Ensure(_ context.Context, name string) error {
	f.ensured = append(f.ensured, name)
	return nil
}

func (f *fakeRunner) Run(_ context.Context, _ string, action string, _ map[string]any) ([]byte, error) {
	f.action = action
	return f.payload, nil
}

func (f *fakeRunner) Permission(string, string) bool {
	return f.allow
}

func (f *fakeRunner) Status(name string) (agentapi.ModuleState, bool) {
	if f.payload == nil {
		return agentapi.ModuleState{}, false
	}
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, true
}

func (f *fakeRunner) Settings(name string) (agentapi.ModuleSettingsPayload, bool) {
	if f.payload == nil {
		return agentapi.ModuleSettingsPayload{}, false
	}
	return agentapi.ModuleSettingsPayload{
		Settings: []agentapi.ModuleSetting{{Key: "demo", Title: "Demo"}},
		Values:   map[string]string{"demo": "1"},
	}, true
}

func (f *fakeRunner) SaveSettings(string, map[string]string) error   { return nil }
func (f *fakeRunner) SetEnabled(context.Context, string, bool) error { return nil }
func (f *fakeRunner) Uninstall(string) error                         { return nil }
func (f *fakeRunner) Modules() []Module                              { return f.modules }

func (f *fakeRunner) RestartWorker(string) {}
func (f *fakeRunner) Rollback(name string) (agentapi.ModuleState, error) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, nil
}

func TestLocalDispatch(t *testing.T) {
	runner := &fakeRunner{payload: []byte(`{"ok":true,"output":"done"}`), allow: true}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })

	var out struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	}
	if err := RunInto(context.Background(), nil, nil, "nginx-control", "test", nil, &out); err != nil {
		t.Fatal(err)
	}
	if len(runner.ensured) != 1 || runner.ensured[0] != "nginx-control" {
		t.Fatalf("unexpected ensure calls %v", runner.ensured)
	}
	if runner.action != "test" || !out.OK || out.Output != "done" {
		t.Fatalf("unexpected dispatch result %+v", out)
	}
}

func TestEnsureWithoutLocalRunner(t *testing.T) {
	SetLocal(nil)
	if err := Ensure(context.Background(), nil, nil, "nginx-control"); err == nil {
		t.Fatal("expected an error without a local runner")
	}
}

func TestRunIntoRejectsInvalidJSON(t *testing.T) {
	SetLocal(&fakeRunner{payload: []byte("not-json")})
	t.Cleanup(func() { SetLocal(nil) })
	var out map[string]any
	if err := RunInto(context.Background(), nil, nil, "nginx-control", "test", nil, &out); err == nil {
		t.Fatal("expected a decode error")
	}
}

func TestRunIntoPropagatesRunnerError(t *testing.T) {
	SetLocal(errorRunner{})
	t.Cleanup(func() { SetLocal(nil) })
	var out map[string]any
	if err := RunInto(context.Background(), nil, nil, "nginx-control", "test", nil, &out); err == nil {
		t.Fatal("expected a runner error")
	}
}

type errorRunner struct{}

func (errorRunner) Ensure(context.Context, string) error { return nil }
func (errorRunner) Run(context.Context, string, string, map[string]any) ([]byte, error) {
	return nil, errors.New("boom")
}
func (errorRunner) Permission(string, string) bool { return false }
func (errorRunner) Status(string) (agentapi.ModuleState, bool) {
	return agentapi.ModuleState{}, false
}
func (errorRunner) Settings(string) (agentapi.ModuleSettingsPayload, bool) {
	return agentapi.ModuleSettingsPayload{}, false
}
func (errorRunner) SaveSettings(string, map[string]string) error   { return errors.New("boom") }
func (errorRunner) SetEnabled(context.Context, string, bool) error { return errors.New("boom") }
func (errorRunner) Modules() []Module                              { return nil }
func (errorRunner) Uninstall(string) error                         { return errors.New("boom") }

func (errorRunner) RestartWorker(string) {}
func (errorRunner) Rollback(string) (agentapi.ModuleState, error) {
	return agentapi.ModuleState{}, errors.New("boom")
}

func TestPermissionAndStatusUseLocalRunner(t *testing.T) {
	runner := &fakeRunner{payload: []byte(`{}`), allow: true}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })

	allowed, err := Permission(context.Background(), nil, nil, "demo", "http")
	if err != nil || !allowed {
		t.Fatalf("unexpected permission result allowed=%v err=%v", allowed, err)
	}
	state, ok := Status(context.Background(), nil, nil, "demo")
	if !ok || !state.Installed || !state.Enabled {
		t.Fatalf("unexpected status %+v ok=%v", state, ok)
	}
	runner.allow = false
	allowed, err = Permission(context.Background(), nil, nil, "demo", "http")
	if err != nil || allowed {
		t.Fatalf("permission must be denied: allowed=%v err=%v", allowed, err)
	}
}

func TestPermissionWithoutRunner(t *testing.T) {
	SetLocal(nil)
	if _, err := Permission(context.Background(), nil, nil, "demo", "http"); err == nil {
		t.Fatal("expected an error without a local runner")
	}
	if _, ok := Status(context.Background(), nil, nil, "demo"); ok {
		t.Fatal("status must be unavailable without a local runner")
	}
}

type enableRunner struct {
	fakeRunner
	calls       []string
	restarted   []string
	rolledBack  []string
	uninstalled []string
}

func (e *enableRunner) SetEnabled(_ context.Context, name string, enabled bool) error {
	e.calls = append(e.calls, fmt.Sprintf("%s=%t", name, enabled))
	return nil
}

func (e *enableRunner) Status(name string) (agentapi.ModuleState, bool) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, true
}

func (e *enableRunner) RestartWorker(name string) { e.restarted = append(e.restarted, name) }

func (e *enableRunner) Uninstall(name string) error {
	e.uninstalled = append(e.uninstalled, name)
	return nil
}

func (e *enableRunner) Rollback(name string) (agentapi.ModuleState, error) {
	e.rolledBack = append(e.rolledBack, name)
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, nil
}

func TestRestartAndRollbackUseLocalRunner(t *testing.T) {
	runner := &enableRunner{}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })

	state, err := RestartWorker(context.Background(), nil, nil, "demo")
	if err != nil || state.Name != "demo" {
		t.Fatalf("unexpected restart result %+v err=%v", state, err)
	}
	state, err = Rollback(context.Background(), nil, nil, "demo")
	if err != nil || state.Name != "demo" {
		t.Fatalf("unexpected rollback result %+v err=%v", state, err)
	}
	if len(runner.restarted) != 1 || len(runner.rolledBack) != 1 {
		t.Fatalf("unexpected calls %v %v", runner.restarted, runner.rolledBack)
	}
}

func TestSetEnabledUsesLocalRunner(t *testing.T) {
	runner := &enableRunner{}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })
	if err := SetEnabled(context.Background(), nil, nil, "demo", true); err != nil {
		t.Fatal(err)
	}
	if err := SetEnabled(context.Background(), nil, nil, "demo", false); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 2 || runner.calls[0] != "demo=true" || runner.calls[1] != "demo=false" {
		t.Fatalf("unexpected calls %v", runner.calls)
	}
}

func TestUninstallUsesLocalRunner(t *testing.T) {
	runner := &enableRunner{}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })
	if err := Uninstall(context.Background(), nil, nil, "demo"); err != nil {
		t.Fatal(err)
	}
	if len(runner.uninstalled) != 1 || runner.uninstalled[0] != "demo" {
		t.Fatalf("unexpected uninstall calls %v", runner.uninstalled)
	}
}

type permRunner struct {
	fakeRunner
	allowed map[string]bool
}

func (p *permRunner) Permission(_ string, permission string) bool {
	return p.allowed[permission]
}

func TestRunWithEnforcesPermissions(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	runner := &permRunner{allowed: map[string]bool{"http": true}, fakeRunner: fakeRunner{payload: []byte(`{}`)}}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })

	if _, err := RunWith(context.Background(), nil, nil, "demo", "http", nil, Options{}); err != nil {
		t.Fatalf("http action must be allowed: %v", err)
	}
	if _, err := RunWith(context.Background(), nil, nil, "demo", "status", nil, Options{}); err == nil {
		t.Fatal("action without the action permission must be denied")
	}
	if _, err := RunWith(context.Background(), nil, nil, "demo", "http", nil, Options{Sensitive: true}); err == nil {
		t.Fatal("sensitive action without the secrets permission must be denied")
	}
}

func TestCapabilitiesResolveLocalProviders(t *testing.T) {
	runner := &fakeRunner{modules: []Module{
		{Scope: "local", Name: "files", Installed: true, Enabled: true, Active: true, Health: "healthy", Provides: []string{"files"}},
		{Scope: "local", Name: "unhealthy", Installed: true, Enabled: true, Active: true, Health: "worker-stopped", Provides: []string{"metrics"}},
		{Scope: "local", Name: "consumer", Installed: true, Enabled: true, Active: true, Capabilities: []string{"files", "settings"}},
		{Scope: "local", Name: "disabled", Installed: true, Enabled: false, Provides: []string{"logs"}},
	}}
	SetLocal(runner)
	t.Cleanup(func() { SetLocal(nil) })

	states, err := Capabilities(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !states["files"].Available || len(states["files"].Providers) != 1 || states["files"].Providers[0].Module != "files" {
		t.Fatalf("files capability = %+v", states["files"])
	}
	if states["metrics"].Available {
		t.Fatal("an unhealthy provider must not make a capability available")
	}
	if states["settings"].Available {
		t.Fatal("a required capability without a provider must be disabled")
	}
	if _, listed := states["settings"]; !listed {
		t.Fatal("a required capability without a provider must still be listed")
	}
	if _, listed := states["logs"]; listed {
		t.Fatal("a disabled module must not require or provide a capability")
	}
}
