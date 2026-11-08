package modules

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

func TestRegistryListsBundledModules(t *testing.T) {
	t.Setenv("NGINX_UI_PLUGINS_DIR", t.TempDir())
	nodemodule.SetLocal(emptyRunner{})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })
	t.Setenv("NGINX_UI_MODULES_DIR", t.TempDir())
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/modules/registry", nil)

	Registry(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Modules []struct {
			Scope     string `json:"scope"`
			Name      string `json:"name"`
			Installed bool   `json:"installed"`
			Available bool   `json:"available"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Modules) == 0 {
		t.Fatal("registry did not list bundled modules")
	}
	found := false
	for _, module := range payload.Modules {
		if module.Scope != "local" {
			t.Fatalf("unexpected scope %q", module.Scope)
		}
		if module.Name == "files" {
			found = true
			if module.Installed {
				t.Fatal("module is installed in an empty host")
			}
		}
	}
	if !found {
		t.Fatal("bundled module files is missing")
	}
}

// registryFixtureRunner describes one installed local module with the manifest
// fields the module manager renders, including the routes and menu a plugin
// contributes.
type registryFixtureRunner struct{ emptyRunner }

func (registryFixtureRunner) Modules() []nodemodule.Module {
	return []nodemodule.Module{{
		Scope: "local", Name: "demo", Version: "1.0.0",
		Installed: true, Enabled: true, Active: true,
		Routes:       []agentapi.ModuleRoute{{Method: "GET", Path: "demo/status"}},
		LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/demo"}},
		Menu:         []agentapi.ModuleMenu{{Path: "/demo", Title: "Demo"}},
	}}
}

func TestRegistryIncludesRoutesAndMenu(t *testing.T) {
	t.Setenv("NGINX_UI_PLUGINS_DIR", t.TempDir())
	t.Setenv("NGINX_UI_MODULES_DIR", t.TempDir())
	nodemodule.SetLocal(registryFixtureRunner{})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/modules/registry", nil)

	Registry(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Modules []struct {
			Name   string `json:"name"`
			Routes []struct {
				Method string `json:"method"`
				Path   string `json:"path"`
			} `json:"routes"`
			LegacyRoutes []struct {
				Prefix string `json:"prefix"`
			} `json:"legacy_routes"`
			Menu []struct {
				Path string `json:"path"`
			} `json:"menu"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, module := range payload.Modules {
		if module.Name != "demo" {
			continue
		}
		found = true
		if len(module.Routes) != 1 || module.Routes[0].Method != "GET" || module.Routes[0].Path != "demo/status" {
			t.Fatalf("unexpected routes %+v", module.Routes)
		}
		if len(module.LegacyRoutes) != 1 || module.LegacyRoutes[0].Prefix != "/api/demo" {
			t.Fatalf("unexpected legacy routes %+v", module.LegacyRoutes)
		}
		if len(module.Menu) != 1 || module.Menu[0].Path != "/demo" {
			t.Fatalf("unexpected menu %+v", module.Menu)
		}
	}
	if !found {
		t.Fatal("registry did not include the fixture module")
	}
}
