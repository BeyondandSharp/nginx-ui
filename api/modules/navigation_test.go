package modules

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

func TestNavigationForLocalNode(t *testing.T) {
	t.Setenv("NGINX_UI_PLUGINS_DIR", t.TempDir())
	nodemodule.SetLocal(emptyRunner{})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/modules/navigation", nil)

	Navigation(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		NodeKind         string           `json:"node_kind"`
		Features         map[string]bool  `json:"features"`
		Menus            []NavigationMenu `json:"menus"`
		Pages            []NavigationPage `json:"pages"`
		UnsupportedPages []string         `json:"unsupported_pages"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.NodeKind != "full" {
		t.Fatalf("unexpected node kind %q", payload.NodeKind)
	}
	if !payload.Features["dashboard"] {
		t.Fatal("core feature dashboard is missing")
	}
	if len(payload.UnsupportedPages) != 0 {
		t.Fatalf("full node reported unsupported pages %v", payload.UnsupportedPages)
	}
	if payload.Menus == nil {
		t.Fatal("menus must be an array")
	}
	if payload.Pages == nil {
		t.Fatal("pages must be an array")
	}
	var dashboard *NavigationPage
	for i := range payload.Pages {
		if payload.Pages[i].Path == "/dashboard" {
			dashboard = &payload.Pages[i]
		}
	}
	if dashboard == nil {
		t.Fatal("dashboard page is missing from the navigation")
	}
	if len(dashboard.MissingCapabilities) != 1 || dashboard.MissingCapabilities[0] != "metrics" {
		t.Fatalf("dashboard missing capabilities = %v, want [metrics] with no collector installed", dashboard.MissingCapabilities)
	}
}
