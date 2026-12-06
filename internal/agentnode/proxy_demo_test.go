package agentnode_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setDemoMode flips the global demo flag for one test.
func setDemoMode(t *testing.T, enabled bool) {
	t.Helper()
	previous := settings.NodeSettings.Demo
	settings.NodeSettings.Demo = enabled
	t.Cleanup(func() { settings.NodeSettings.Demo = previous })
}

// requireDemoBlocked asserts the refusal the demo middleware returns. The body
// carries the 40300 code; the HTTP status stays what BlockInDemo already used
// for route-level demo refusals (the web UI signs out on a 403 carrying its
// token, so a demo refusal must not look like an authentication failure).
func requireDemoBlocked(t *testing.T, body string) {
	t.Helper()
	assert.Contains(t, body, `"code":40300`)
	assert.Contains(t, body, "disabled in demo mode")
}

// sendNodeMethodRequest sends one request to the controller selecting nodeID.
func sendNodeMethodRequest(t *testing.T, server *httptest.Server, method, target string, nodeID uint64) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, server.URL+target, nil)
	require.NoError(t, err)
	request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	request.Header.Set("X-Node-Secret", settings.NodeSettings.Secret)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(body)
}

func TestDemoGuardsApplyToDispatchAndProxy(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", true)
	setDemoMode(t, true)

	handlers := &dispatchHandlers{}
	original := func(c *gin.Context) {
		handlers.original.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "original"})
	}
	dispatched := func(c *gin.Context) {
		handlers.dispatched.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "agentnode"})
	}

	router := gin.New()
	group := router.Group("/api", middleware.AuthRequired(), middleware.Proxy())
	group.GET("/demo-denied", middleware.RejectInDemo(), original)
	group.POST("/demo-denied", middleware.RejectInDemo(), original)
	group.GET("/demo-readonly", middleware.DemoReadOnly(), original)
	group.POST("/demo-readonly", middleware.DemoReadOnly(), original)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, route := range []string{"/api/demo-denied", "/api/demo-readonly"} {
			agentnode.Register(method, route, "cert_sync", dispatched)
		}
	}
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	reset := func() {
		handlers.dispatched.Store(false)
		handlers.original.Store(false)
	}

	// Dispatch path: a standalone node would be handled locally, but the demo
	// guard has to fire in the proxy layer first.
	reset()
	_, body := sendNodeMethodRequest(t, server, http.MethodGet, "/api/demo-denied", node.ID)
	requireDemoBlocked(t, body)
	assert.False(t, handlers.dispatched.Load())
	assert.False(t, handlers.original.Load())
	assert.Zero(t, fixture.fake.infoRequests.Load(), "demo refusal must happen before classification")

	reset()
	_, body = sendNodeMethodRequest(t, server, http.MethodGet, "/api/demo-readonly", node.ID)
	assert.False(t, handlers.original.Load())
	assert.True(t, handlers.dispatched.Load(), "DemoReadOnly must allow reads")

	// DemoReadOnly: a write is refused on the dispatch path too.
	reset()
	_, body = sendNodeMethodRequest(t, server, http.MethodPost, "/api/demo-readonly", node.ID)
	requireDemoBlocked(t, body)
	assert.False(t, handlers.dispatched.Load())
	assert.False(t, handlers.original.Load())

	// Proxy path: a legacy node keeps being proxied, but the demo refusal still
	// happens before anything is forwarded.
	fixture.fake.setMode(fakeLegacy)
	agentnode.ResetInfoCache()
	reset()
	proxyBefore := fixture.fake.proxyRequests.Load()
	infoBefore := fixture.fake.infoRequests.Load()
	_, body = sendNodeMethodRequest(t, server, http.MethodGet, "/api/demo-denied", node.ID)
	requireDemoBlocked(t, body)
	assert.Equal(t, proxyBefore, fixture.fake.proxyRequests.Load(), "nothing may be forwarded in demo mode")
	assert.Equal(t, infoBefore, fixture.fake.infoRequests.Load())
	assert.False(t, handlers.dispatched.Load())
	assert.False(t, handlers.original.Load())

	// Non-demo mode: both paths behave exactly as before.
	setDemoMode(t, false)
	fixture.fake.setMode(fakeStandalone)
	agentnode.ResetInfoCache()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, route := range []string{"/api/demo-denied", "/api/demo-readonly"} {
			reset()
			status, body := sendNodeMethodRequest(t, server, method, route, node.ID)
			require.Equal(t, http.StatusOK, status, body)
			assert.True(t, handlers.dispatched.Load(), "%s %s must be dispatched", method, route)
			assert.False(t, handlers.original.Load())
		}
	}
}
