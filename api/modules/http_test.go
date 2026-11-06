package modules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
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
