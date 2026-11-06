package modules

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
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
