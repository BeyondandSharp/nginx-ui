package modules

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

type fakeSettingsModule struct {
	values map[string]string
}

func (f *fakeSettingsModule) Ensure(context.Context, string) error { return nil }
func (f *fakeSettingsModule) Run(context.Context, string, string, map[string]any) ([]byte, error) {
	return []byte(`{}`), nil
}
func (f *fakeSettingsModule) Permission(string, string) bool { return true }
func (f *fakeSettingsModule) Status(name string) (agentapi.ModuleState, bool) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, true
}
func (f *fakeSettingsModule) Settings(name string) (agentapi.ModuleSettingsPayload, bool) {
	return agentapi.ModuleSettingsPayload{
		Settings: []agentapi.ModuleSetting{{Key: "resolver", Title: "DNS resolver", Type: "string"}},
		Values:   f.values,
	}, true
}
func (f *fakeSettingsModule) SaveSettings(_ string, values map[string]string) error {
	f.values = values
	return nil
}
func (f *fakeSettingsModule) SetEnabled(context.Context, string, bool) error { return nil }
func (f *fakeSettingsModule) Uninstall(string) error                         { return nil }
func (f *fakeSettingsModule) Modules() []nodemodule.Module                   { return nil }

func (f *fakeSettingsModule) RestartWorker(string) {}
func (f *fakeSettingsModule) Rollback(name string) (agentapi.ModuleState, error) {
	return agentapi.ModuleState{Name: name, Installed: true, Enabled: true, Active: true}, nil
}

func settingsContext(method, body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(method, "/api/modules/demo/settings", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Params = gin.Params{{Key: "name", Value: "demo"}}
	return context, recorder
}

func TestSettingsReadAndUpdate(t *testing.T) {
	module := &fakeSettingsModule{values: map[string]string{"resolver": "1.1.1.1"}}
	nodemodule.SetLocal(module)
	t.Cleanup(func() { nodemodule.SetLocal(nil) })

	context, recorder := settingsContext(http.MethodGet, "")
	GetSettings(context)
	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload agentapi.ModuleSettingsPayload
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Values["resolver"] != "1.1.1.1" || len(payload.Settings) != 1 {
		t.Fatalf("unexpected settings payload %+v", payload)
	}

	context, recorder = settingsContext(http.MethodPut, `{"values":{"resolver":"9.9.9.9"}}`)
	UpdateSettings(context)
	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	if module.values["resolver"] != "9.9.9.9" {
		t.Fatalf("settings were not saved: %v", module.values)
	}
}
