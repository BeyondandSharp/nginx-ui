package modules

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
		if module.Name == "nginx-apply" {
			found = true
			if module.Installed {
				t.Fatal("module is installed in an empty host")
			}
		}
	}
	if !found {
		t.Fatal("bundled module nginx-apply is missing")
	}
}
