package agentnode_test

import (
	"net/http"
	"testing"

	agentnodeapi "github.com/0xJacky/Nginx-UI/api/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/router"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy/logger"
)

// TestRegisteredRoutesCorrespondToProxiedRoutes keeps the dispatch registry
// aligned with the routes the node proxy actually mounts. A registration for a
// route that does not exist would never be reached, and one for a route mounted
// outside the proxy would never be dispatched either.
func TestRegisteredRoutesCorrespondToProxiedRoutes(t *testing.T) {
	logger.Init("fatal")
	gin.SetMode(gin.TestMode)

	agentnodeapi.Register()

	engine := gin.New()
	proxyGroup := engine.Group("/api")
	for _, register := range router.ProxiedRouters {
		register(proxyGroup)
	}
	wsGroup := engine.Group("/api")
	for _, register := range router.ProxiedWebSocketRouters {
		register(wsGroup)
	}

	mounted := make(map[string]bool, len(engine.Routes()))
	for _, route := range engine.Routes() {
		mounted[route.Method+" "+route.Path] = true
	}

	registrations := agentnode.Registrations()
	require.NotEmpty(t, registrations)
	uiCapabilities := agentnode.AllUICapabilities()
	for _, registration := range registrations {
		assert.Contains(t, mounted, registration.Method+" "+registration.Route,
			"dispatch is registered for a route the node proxy does not mount")
		if registration.Capability != "" {
			assert.Contains(t, uiCapabilities, registration.Capability,
				"dispatch is registered with an unknown capability")
		}
	}

	// The node list belongs to the controller; a standalone agent has no node
	// database, so the selected node must get the controller's answer.
	var nodeList *agentnode.Registration
	for i := range registrations {
		registration := registrations[i]
		if registration.Method == http.MethodGet && registration.Route == "/api/nodes" {
			nodeList = &registration
		}
	}
	require.NotNil(t, nodeList, "GET /api/nodes must be dispatched to the controller")
	assert.Empty(t, nodeList.Capability)
	assert.Contains(t, mounted, "GET /api/nodes")

	// The event bus is a controller feature. A standalone agent has none, so
	// the browser must reach this controller's bus while an agent node is
	// selected instead of a proxied route that answers 404.
	var eventBus *agentnode.Registration
	for i := range registrations {
		registration := registrations[i]
		if registration.Method == http.MethodGet && registration.Route == "/api/events" {
			eventBus = &registration
		}
	}
	require.NotNil(t, eventBus, "GET /api/events must be dispatched to the controller")
	assert.Empty(t, eventBus.Capability)
	assert.Contains(t, mounted, "GET /api/events")

	// The configuration editor loads this controller's directive catalog; the
	// standalone agent has no such route.
	var directiveCatalog *agentnode.Registration
	for i := range registrations {
		registration := registrations[i]
		if registration.Method == http.MethodGet && registration.Route == "/api/nginx/directives" {
			directiveCatalog = &registration
		}
	}
	require.NotNil(t, directiveCatalog, "GET /api/nginx/directives must be dispatched to the controller")
	assert.Empty(t, directiveCatalog.Capability)
	assert.Contains(t, mounted, "GET /api/nginx/directives")
}
