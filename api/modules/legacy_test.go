package modules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestNormalisePrefix(t *testing.T) {
	assert.Equal(t, "/api/sites", normalisePrefix("/api/sites/"))
	assert.Equal(t, "/api/sites", normalisePrefix("  /api/sites  "))
	assert.Equal(t, "", normalisePrefix(" / "))
}

func TestLegacyClaim(t *testing.T) {
	routes := []agentapi.ModuleLegacyRoute{
		{Prefix: "/api/sites/"},
		{Prefix: " /api/dns "},
		{Prefix: ""},
	}
	assert.True(t, legacyClaim(routes, "/api/sites"))
	assert.True(t, legacyClaim(routes, "/api/sites/list"))
	assert.True(t, legacyClaim(routes, "/api/dns/domains/1/records"))
	assert.False(t, legacyClaim(routes, "/api/sitesx"))
	assert.False(t, legacyClaim(routes, "/api/streams/list"))
	assert.False(t, legacyClaim(nil, "/api/sites"))
}

func TestRouteClaim(t *testing.T) {
	routes := []agentapi.ModuleRoute{
		{Method: "get", Path: "/dns/records"},
		{Method: "POST", Path: "sites/list/"},
	}
	assert.True(t, routeClaim(routes, "GET", "dns/records"))
	assert.True(t, routeClaim(routes, "post", "sites/list"))
	assert.False(t, routeClaim(routes, "POST", "dns/records"))
	assert.False(t, routeClaim(routes, "GET", "dns/records/1"))
}

func TestClaimPath(t *testing.T) {
	prefixes := []string{"/api/sites", "/api/dns"}
	assert.True(t, claimPath(prefixes, "/api/sites"))
	assert.True(t, claimPath(prefixes, "/api/dns/domains"))
	assert.False(t, claimPath(prefixes, "/api/analytic"))
	assert.False(t, claimPath(nil, "/api/sites"))
}

type legacyRunner struct {
	emptyRunner
	ran string
}

func (l *legacyRunner) Modules() []nodemodule.Module {
	return []nodemodule.Module{{
		Scope: "local", Name: "demo", Installed: true, Enabled: true, Active: true,
		LegacyRoutes: []agentapi.ModuleLegacyRoute{{Prefix: "/api/demo"}},
	}}
}

func (l *legacyRunner) Run(_ context.Context, _ string, _ string, _ map[string]any) ([]byte, error) {
	l.ran = "demo"
	return []byte(`{"ok":true}`), nil
}

func TestLegacyDispatchUsesLocalModule(t *testing.T) {
	runner := &legacyRunner{}
	nodemodule.SetLocal(runner)
	t.Cleanup(func() {
		nodemodule.SetLocal(nil)
		ResetClaimCache(0)
	})
	ResetClaimCache(0)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/demo/run", strings.NewReader(`{}`))

	if !hasLegacyClaim(context, "/api/demo/run") {
		t.Fatal("claim was not detected")
	}
	if !dispatchToModule(context, "/api/demo/run", true) {
		t.Fatal("request was not dispatched")
	}
	if runner.ran != "demo" {
		t.Fatal("module was not invoked")
	}
	if recorder.Code != http.StatusOK || recorder.Body.String() != `{"ok":true}` {
		t.Fatalf("unexpected response %d %q", recorder.Code, recorder.Body.String())
	}
}
