package modules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

type fakeHTTPModule struct {
	allow   bool
	payload []byte
}

func (f fakeHTTPModule) Ensure(context.Context, string) error { return nil }
func (f fakeHTTPModule) Run(context.Context, string, string, map[string]any) ([]byte, error) {
	return f.payload, nil
}
func (f fakeHTTPModule) Permission(string, string) bool { return f.allow }
func (f fakeHTTPModule) Status(name string) (agentapi.ModuleState, bool) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, true
}
func (f fakeHTTPModule) Settings(string) (agentapi.ModuleSettingsPayload, bool) {
	return agentapi.ModuleSettingsPayload{}, false
}
func (f fakeHTTPModule) SaveSettings(string, map[string]string) error   { return nil }
func (f fakeHTTPModule) SetEnabled(context.Context, string, bool) error { return nil }
func (f fakeHTTPModule) Uninstall(string) error                         { return nil }
func (f fakeHTTPModule) Modules() []nodemodule.Module                   { return nil }

func (f fakeHTTPModule) RestartWorker(string) {}
func (f fakeHTTPModule) Rollback(name string) (agentapi.ModuleState, error) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, nil
}

func newModuleContext(method, path string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(method, path, nil)
	context.Params = gin.Params{
		{Key: "name", Value: "demo"},
		{Key: "path", Value: "/index.js"},
	}
	return context, recorder
}

func TestHTTPProxyServesAgentAndLocalModule(t *testing.T) {
	nodemodule.SetLocal(fakeHTTPModule{allow: true, payload: []byte(`console.log("ok")`)})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })

	context, recorder := newModuleContext(http.MethodGet, "/api/modules/demo/http/index.js")
	HTTPProxy(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Body.String() != `console.log("ok")` {
		t.Fatalf("unexpected body %q", recorder.Body.String())
	}
}

func TestHTTPProxyRejectsMissingPermission(t *testing.T) {
	nodemodule.SetLocal(fakeHTTPModule{allow: false, payload: []byte(`{}`)})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })

	context, recorder := newModuleContext(http.MethodGet, "/api/modules/demo/http/index.js")
	HTTPProxy(context)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
}

// recordingHTTPModule captures the params HTTPProxy forwards to the module.
type recordingHTTPModule struct {
	fakeHTTPModule
	params map[string]any
}

func (r *recordingHTTPModule) Run(_ context.Context, _ string, _ string, params map[string]any) ([]byte, error) {
	r.params = params
	return []byte(`{"ok":true}`), nil
}

// TestHTTPProxyPassesReadOnlyToken covers the context an artifact handler cannot
// read itself: a module page served through HTTPProxy must learn whether the
// caller is a read-only service token.
func TestHTTPProxyPassesReadOnlyToken(t *testing.T) {
	cases := []struct {
		name      string
		principal *internalmcp.ServiceTokenPrincipal
		want      bool
	}{
		{name: "interactive request", want: false},
		{
			name:      "read-only service token",
			principal: &internalmcp.ServiceTokenPrincipal{Scopes: []string{model.APITokenScopeRead}},
			want:      true,
		},
		{
			name:      "read-write service token",
			principal: &internalmcp.ServiceTokenPrincipal{Scopes: []string{model.APITokenScopeWrite}},
			want:      false,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runner := &recordingHTTPModule{fakeHTTPModule: fakeHTTPModule{allow: true, payload: []byte(`{}`)}}
			nodemodule.SetLocal(runner)
			t.Cleanup(func() { nodemodule.SetLocal(nil) })

			context, recorder := newModuleContext(http.MethodGet, "/api/modules/demo/http/index.js")
			if test.principal != nil {
				context.Set(internalmcp.ServiceTokenPrincipalKey, test.principal)
			}
			HTTPProxy(context)

			if recorder.Code != http.StatusOK {
				t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
			}
			if runner.params["read_only_token"] != test.want {
				t.Fatalf("read_only_token = %v, want %v", runner.params["read_only_token"], test.want)
			}
		})
	}
}

type hostRunner struct {
	emptyRunner
	host *coremodules.Host
}

func (r hostRunner) Run(ctx context.Context, name, action string, params map[string]any) ([]byte, error) {
	return r.host.RunAction(ctx, name, action, params)
}

func (r hostRunner) Permission(name, permission string) bool {
	return r.host.Permission(name, permission)
}

func TestHTTPProxyServesRealLocalModule(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := coremodules.New(coremodules.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nwhile read line; do printf '%s\\n' '{\"status\":200,\"content_type\":\"text/plain\",\"body\":\"hello module\"}'; done\n")
	sum := sha256.Sum256(script)
	manifest := agentapi.ModuleManifest{
		Name: "page", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "page.sh", SHA256: hex.EncodeToString(sum[:]), Runtime: "worker",
		Permissions: []string{"http"},
	}
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	nodemodule.SetLocal(hostRunner{host: host})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/modules/page/http/index.txt", nil)
	context.Params = gin.Params{
		{Key: "name", Value: "page"},
		{Key: "path", Value: "/index.txt"},
	}

	HTTPProxy(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Body.String() != "hello module" {
		t.Fatalf("unexpected body %q", recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/plain" {
		t.Fatalf("unexpected content type %q", got)
	}
}
