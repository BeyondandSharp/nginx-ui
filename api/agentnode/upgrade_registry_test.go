package agentnode_test

import (
	"testing"

	agentnodeapi "github.com/0xJacky/Nginx-UI/api/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/router"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy/logger"
)

// upgradeDispatchRoutes is every upgrade request a standalone agent node cannot
// answer itself. Each one must be handled by the controller.
var upgradeDispatchRoutes = []string{
	"GET /api/upgrade/release",
	"GET /api/upgrade/channel",
	"POST /api/upgrade/channel",
	"GET /api/upgrade/perform",
}

// TestAgentUpgradeDispatchRegistry pins the upgrade dispatch table and keeps
// GET /api/upgrade/current proxied: the agent answers it so the instance id
// changes with every agent boot.
func TestAgentUpgradeDispatchRegistry(t *testing.T) {
	logger.Init("fatal")
	gin.SetMode(gin.TestMode)

	agentnodeapi.Register()

	registrations := make(map[string]agentnode.Registration)
	for _, registration := range agentnode.Registrations() {
		registrations[registration.Method+" "+registration.Route] = registration
	}
	for _, route := range upgradeDispatchRoutes {
		registration, ok := registrations[route]
		require.True(t, ok, "%s must be handled by the controller on a standalone agent", route)
		assert.Equal(t, agentnode.UICapUpgrade, registration.Capability, route)
	}
	assert.NotContains(t, registrations, "GET /api/upgrade/current",
		"the current version must keep being proxied to the agent")

	// The routes must exist in the proxied tables, otherwise the request would
	// never reach the dispatch middleware.
	engine := gin.New()
	group := engine.Group("/api")
	for _, register := range router.ProxiedRouters {
		register(group)
	}
	for _, register := range router.ProxiedWebSocketRouters {
		register(group)
	}
	mounted := make(map[string]bool, len(engine.Routes()))
	for _, route := range engine.Routes() {
		mounted[route.Method+" "+route.Path] = true
	}
	for _, route := range upgradeDispatchRoutes {
		assert.True(t, mounted[route], "%s is not mounted behind the node proxy", route)
	}
	assert.True(t, mounted["GET /api/upgrade/current"],
		"GET /api/upgrade/current must keep being mounted behind the node proxy")
}
