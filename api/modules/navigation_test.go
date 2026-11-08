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
	// The dashboard page belongs to the metrics-display artifact. Point the
	// artifact directory at an empty root so no installed module contributes a
	// page and the core-reported state is deterministic.
	t.Setenv("NGINX_UI_MODULES_DIR", t.TempDir())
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
	// The dashboard page moved into the metrics-display artifact, so a core
	// without the artifact no longer reports it.
	for i := range payload.Pages {
		if payload.Pages[i].Path == "/dashboard" {
			t.Fatalf("dashboard page is still reported by the core without the artifact: %+v", payload.Pages[i])
		}
	}
	// A page whose capability has no provider keeps its missing capabilities.
	var sites *NavigationPage
	for i := range payload.Pages {
		if payload.Pages[i].Path == "/sites" {
			sites = &payload.Pages[i]
		}
	}
	if sites == nil {
		t.Fatal("sites page is missing from the navigation")
	}
	if len(sites.MissingCapabilities) != 1 || sites.MissingCapabilities[0] != "files" {
		t.Fatalf("sites missing capabilities = %v, want [files] with no files provider", sites.MissingCapabilities)
	}
}
