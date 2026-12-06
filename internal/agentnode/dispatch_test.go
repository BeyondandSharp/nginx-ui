package agentnode

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	legacyInfoJSON = `{"agent_mode":true,"agent_protocol":1,"capabilities":["nginx","sites"]}`
	fullInfoJSON   = `{"agent_mode":false,"agent_protocol":1,"capabilities":null}`
)

// dispatchFixture builds an engine whose middleware mimics the node proxy
// insertion point: it puts the node in the context and stops the chain when
// Dispatch handled the request.
type dispatchFixture struct {
	engine     *gin.Engine
	dispatched bool
	original   bool
}

func newDispatchFixture(t *testing.T, node *model.Node) *dispatchFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	resetDispatchRegistry()
	fixture := &dispatchFixture{engine: gin.New()}
	fixture.engine.Use(func(c *gin.Context) {
		if node != nil {
			c.Set(NodeContextKey, node)
		}
		if Dispatch(c) {
			// The node proxy aborts the request after dispatch; a handler that
			// returned would otherwise fall through to the original route
			// handler.
			c.Abort()
			return
		}
		c.Next()
	})
	fixture.engine.GET("/api/dispatch-test", func(c *gin.Context) {
		fixture.original = true
		c.JSON(http.StatusOK, gin.H{"handler": "original"})
	})
	return fixture
}

func (f *dispatchFixture) serve(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	f.engine.ServeHTTP(recorder, httptest.NewRequest(method, target, nil))
	return recorder
}

func registerDispatchTestRoute(fixture *dispatchFixture) {
	Register(http.MethodGet, "/api/dispatch-test", "sites", func(c *gin.Context) {
		fixture.dispatched = true
		c.JSON(http.StatusOK, gin.H{"handler": "agentnode"})
	})
}

func TestDispatchOnlyForStandaloneAgent(t *testing.T) {
	tests := []struct {
		name       string
		payload    string
		wantLocal  bool
		wantStatus int
	}{
		{"standalone agent", standaloneInfoJSON, false, http.StatusOK},
		{"legacy agent", legacyInfoJSON, false, http.StatusOK},
		{"full instance", fullInfoJSON, false, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withTestSettings(t)
			database := newTestDB(t)
			server, _ := newInfoServer(t, tt.payload, http.StatusOK, 0)
			node := newTestAgentNode(t, database, "agent", server.URL)

			fixture := newDispatchFixture(t, node)
			registerDispatchTestRoute(fixture)
			recorder := fixture.serve(t, http.MethodGet, "/api/dispatch-test")
			require.Equal(t, tt.wantStatus, recorder.Code, recorder.Body.String())

			wantDispatched := tt.payload == standaloneInfoJSON
			assert.Equal(t, wantDispatched, fixture.dispatched)
			assert.Equal(t, !wantDispatched, fixture.original)
		})
	}
}

func TestDispatchWithoutNodeKeepsLocalHandler(t *testing.T) {
	withTestSettings(t)
	fixture := newDispatchFixture(t, nil)
	registerDispatchTestRoute(fixture)

	fixture.serve(t, http.MethodGet, "/api/dispatch-test")
	assert.False(t, fixture.dispatched)
	assert.True(t, fixture.original)
}

func TestDispatchWithoutRegistrationKeepsLocalHandler(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, _ := newInfoServer(t, standaloneInfoJSON, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	fixture := newDispatchFixture(t, node)
	// No registration for the route: a standalone agent keeps being proxied.
	fixture.serve(t, http.MethodGet, "/api/dispatch-test")
	assert.False(t, fixture.dispatched)
	assert.True(t, fixture.original)

	// A registration for another method must not match either.
	Register(http.MethodPost, "/api/dispatch-test", "sites", func(*gin.Context) {})
	fixture.serve(t, http.MethodGet, "/api/dispatch-test")
	assert.False(t, fixture.dispatched)
	assert.True(t, fixture.original)
}

func TestDispatchKeepsProxyingWhenClassificationFails(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, _ := newInfoServer(t, standaloneInfoJSON, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)
	server.Close()

	fixture := newDispatchFixture(t, node)
	registerDispatchTestRoute(fixture)
	fixture.serve(t, http.MethodGet, "/api/dispatch-test")
	assert.False(t, fixture.dispatched)
	assert.True(t, fixture.original)
}

func TestRegisterIgnoresNilHandler(t *testing.T) {
	resetDispatchRegistry()
	before := len(Registrations())
	Register(http.MethodGet, "/api/nil-handler", "sites", nil)
	assert.Len(t, Registrations(), before)
}

func TestNodeFromContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	_, ok := NodeFromContext(c)
	assert.False(t, ok)
	assert.Zero(t, SelectedNodeID(c))

	node := &model.Node{Model: model.Model{ID: 7}, Name: "agent"}
	c.Set(NodeContextKey, node)
	fromContext, ok := NodeFromContext(c)
	require.True(t, ok)
	assert.Same(t, node, fromContext)
	assert.Equal(t, uint64(7), SelectedNodeID(c))

	c.Set(NodeContextKey, "not a node")
	_, ok = NodeFromContext(c)
	assert.False(t, ok)

	var nilNode *model.Node
	c.Set(NodeContextKey, nilNode)
	_, ok = NodeFromContext(c)
	assert.False(t, ok)
}
