package agentnode_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type fakeAgentMode int32

const (
	fakeStandalone fakeAgentMode = iota
	fakeLegacy
	fakeFullInstance
)

// fakeAgentServer stands in for a node: it answers the classification request
// and echoes anything the node proxy forwards.
type fakeAgentServer struct {
	server        *httptest.Server
	mode          atomic.Int32
	infoRequests  atomic.Int64
	proxyRequests atomic.Int64
	mu            sync.Mutex
	lastProxyPath string
}

func newFakeAgentServer(t *testing.T) *fakeAgentServer {
	t.Helper()
	fake := &fakeAgentServer{}
	fake.mode.Store(int32(fakeStandalone))
	fake.server = httptest.NewServer(fake)
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeAgentServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/agent/info" {
		f.infoRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch fakeAgentMode(f.mode.Load()) {
		case fakeLegacy:
			_, _ = io.WriteString(w, `{"agent_mode":true,"agent_protocol":1,"capabilities":["nginx","sites"]}`)
		case fakeFullInstance:
			_, _ = io.WriteString(w, `{"agent_mode":false,"agent_protocol":1,"capabilities":null}`)
		default:
			_, _ = io.WriteString(w, `{"agent_mode":true,"agent_protocol":2,"capabilities":["nginx","files","sites","probe"],"conf_dir":"/srv/nginx"}`)
		}
		return
	}
	f.proxyRequests.Add(1)
	f.mu.Lock()
	f.lastProxyPath = r.URL.Path
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"proxied":true}`)
}

func (f *fakeAgentServer) setMode(mode fakeAgentMode) {
	f.mode.Store(int32(mode))
}

type proxyDispatchFixture struct {
	db   *gorm.DB
	fake *fakeAgentServer
}

func setupProxyDispatchFixture(t *testing.T) *proxyDispatchFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalCrypto := settings.CryptoSettings.Secret
	originalSecret := settings.NodeSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "agentnode-proxy-test-root"
	settings.NodeSettings.Secret = "agentnode-proxy-test-secret"
	settings.NodeSettings.InstanceID = "22222222-2222-4222-8222-222222222222"
	agentnode.ResetInfoCache()
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.Secret = originalSecret
		settings.NodeSettings.InstanceID = originalInstanceID
		agentnode.ResetInfoCache()
		model.Use(nil)
	})

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}, &model.User{}))
	model.Use(database)
	query.SetDefault(database)

	return &proxyDispatchFixture{db: database, fake: newFakeAgentServer(t)}
}

// newNode stores a legacy-authenticated node pointing at the fake agent.
func (f *proxyDispatchFixture) newNode(t *testing.T, name string, enabled bool) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             name,
		URL:              f.fake.server.URL,
		Enabled:          enabled,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, f.db.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("agentnode-proxy-test-secret"))
	require.NoError(t, err)
	require.NoError(t, f.db.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, f.db.First(node, node.ID).Error)
	return node
}

type dispatchHandlers struct {
	original   atomic.Bool
	dispatched atomic.Bool
}

// newRESTController mounts the real node proxy middleware on test routes that
// mimic the routes the controller answers itself for a standalone agent. A real
// HTTP server is used because the proxy path needs a ResponseWriter that
// supports CloseNotify.
func newRESTController(t *testing.T, handlers *dispatchHandlers) *httptest.Server {
	t.Helper()
	router := gin.New()
	group := router.Group("/api", middleware.AuthRequired(), middleware.Proxy())
	original := func(c *gin.Context) {
		handlers.original.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "original"})
	}
	dispatched := func(c *gin.Context) {
		handlers.dispatched.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "agentnode"})
	}
	group.GET("/dispatch-test", original)
	group.GET("/dispatch-guarded", middleware.RequireInteractiveUser(), original)
	group.GET("/dispatch-param/:name", original)

	agentnode.Register(http.MethodGet, "/api/dispatch-test", "sites", dispatched)
	agentnode.Register(http.MethodGet, "/api/dispatch-guarded", "sites", dispatched)
	agentnode.Register(http.MethodGet, "/api/dispatch-param/:name", "sites", dispatched)

	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func sendNodeRequest(t *testing.T, server *httptest.Server, target string, nodeID uint64) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+target, nil)
	require.NoError(t, err)
	if nodeID != 0 {
		request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	request.Header.Set("X-Node-Secret", settings.NodeSettings.Secret)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(body)
}

func TestProxyDispatchesOnlyStandaloneAgent(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", true)
	handlers := &dispatchHandlers{}
	server := newRESTController(t, handlers)

	// A standalone agent: the controller handles the route itself.
	status, body := sendNodeRequest(t, server, "/api/dispatch-test", node.ID)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"handler":"agentnode"`)
	assert.True(t, handlers.dispatched.Load())
	assert.False(t, handlers.original.Load())
	assert.EqualValues(t, 1, fixture.fake.infoRequests.Load())
	assert.Zero(t, fixture.fake.proxyRequests.Load())

	// A legacy agent and a full instance keep being proxied unchanged.
	for _, mode := range []fakeAgentMode{fakeLegacy, fakeFullInstance} {
		fixture.fake.setMode(mode)
		agentnode.ResetInfoCache()
		handlers.dispatched.Store(false)
		handlers.original.Store(false)
		proxyBefore := fixture.fake.proxyRequests.Load()

		status, body = sendNodeRequest(t, server, "/api/dispatch-test", node.ID)
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, `"proxied":true`)
		assert.False(t, handlers.dispatched.Load())
		assert.False(t, handlers.original.Load())
		assert.Greater(t, fixture.fake.proxyRequests.Load(), proxyBefore)
	}
}

func TestProxyDoesNotDispatchLocalRequest(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	fixture.newNode(t, "agent", true)
	handlers := &dispatchHandlers{}
	server := newRESTController(t, handlers)

	status, body := sendNodeRequest(t, server, "/api/dispatch-test", 0)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"handler":"original"`)
	assert.True(t, handlers.original.Load())
	assert.False(t, handlers.dispatched.Load())
	assert.Zero(t, fixture.fake.infoRequests.Load())
}

func TestProxyNeverSendsDisabledNodeToDispatch(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", false)
	handlers := &dispatchHandlers{}
	server := newRESTController(t, handlers)

	status, body := sendNodeRequest(t, server, "/api/dispatch-test", node.ID)
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.False(t, handlers.dispatched.Load())
	assert.False(t, handlers.original.Load())
	assert.Zero(t, fixture.fake.infoRequests.Load(), "a disabled node must not even be classified")
	assert.Zero(t, fixture.fake.proxyRequests.Load())
}

func TestProxyDispatchRunsAfterAuthorization(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", true)
	handlers := &dispatchHandlers{}
	server := newRESTController(t, handlers)

	// RequireInteractiveUser refuses a node principal before dispatch.
	status, body := sendNodeRequest(t, server, "/api/dispatch-guarded", node.ID)
	require.Equal(t, http.StatusForbidden, status, body)
	assert.False(t, handlers.dispatched.Load())
	assert.False(t, handlers.original.Load())
	assert.Zero(t, fixture.fake.infoRequests.Load())

	// A non-canonical path is refused before the node is even loaded.
	status, body = sendNodeRequest(t, server, "/api/dispatch-param/a%2eb", node.ID)
	require.Equal(t, http.StatusBadRequest, status, body)
	assert.False(t, handlers.dispatched.Load())
	assert.Zero(t, fixture.fake.infoRequests.Load())

	// Unauthenticated callers never reach dispatch.
	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/dispatch-test", nil)
	require.NoError(t, err)
	request.Header.Set("X-Node-ID", strconv.FormatUint(node.ID, 10))
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusForbidden, response.StatusCode)
	assert.False(t, handlers.dispatched.Load())
	assert.Zero(t, fixture.fake.infoRequests.Load())
}

func TestProxyDispatchRequiresCallerAuthorization(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", true)

	var dispatched atomic.Bool
	original := func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"handler": "original"})
	}
	dispatch := func(c *gin.Context) {
		dispatched.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "agentnode"})
	}

	router := gin.New()
	principal := func(c *gin.Context) {
		c.Set("ProxyNodeID", strconv.FormatUint(node.ID, 10))
		switch c.GetHeader("X-Test-Principal") {
		case "read-token":
			c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
				Scopes: []string{model.APITokenScopeRead},
			})
		case "two-factor-user":
			c.Set("user", &model.User{Role: model.UserRoleAdmin, EnabledTwoFA: true})
		default:
			c.Set("user", &model.User{Role: model.UserRoleAdmin})
		}
	}
	group := router.Group("/api", principal, middleware.Proxy())
	group.POST("/dispatch-secure", middleware.RequireSecureSession(), original)
	group.POST("/dispatch-verified", middleware.RequireVerifiedTwoFactorOrProxy("two-factor authentication is required"), original)
	agentnode.Register(http.MethodPost, "/api/dispatch-secure", "files", dispatch)
	agentnode.Register(http.MethodPost, "/api/dispatch-verified", "files", dispatch)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	post := func(target, principalKind string) (int, string) {
		request, err := http.NewRequest(http.MethodPost, server.URL+target, nil)
		require.NoError(t, err)
		request.Header.Set("X-Test-Principal", principalKind)
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		return response.StatusCode, string(body)
	}

	// A read-only service token cannot reach a write route through dispatch.
	status, body := post("/api/dispatch-secure", "read-token")
	require.Equal(t, http.StatusForbidden, status, body)
	assert.False(t, dispatched.Load())

	// A user with a second factor but no verified secure session is refused.
	status, body = post("/api/dispatch-secure", "two-factor-user")
	require.Equal(t, http.StatusUnauthorized, status, body)
	assert.False(t, dispatched.Load())

	// A route that requires a verified second factor refuses a plain session.
	status, body = post("/api/dispatch-verified", "plain-user")
	require.Equal(t, http.StatusUnauthorized, status, body)
	assert.False(t, dispatched.Load())

	assert.Zero(t, fixture.fake.infoRequests.Load(), "authorization must fail before classification")
	assert.Zero(t, fixture.fake.proxyRequests.Load(), "nothing may be proxied when authorization fails")
}

func TestProxyWsDispatchesStandaloneAgent(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", true)

	var original, dispatched atomic.Bool
	router := gin.New()
	group := router.Group("/api", middleware.AuthRequiredWS(), middleware.ProxyWs())
	group.GET("/dispatch-ws", func(c *gin.Context) {
		original.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "original"})
	})
	agentnode.Register(http.MethodGet, "/api/dispatch-ws", "upstream", func(c *gin.Context) {
		dispatched.Store(true)
		c.AbortWithStatusJSON(http.StatusTeapot, gin.H{"handler": "agentnode"})
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	status, body := sendNodeRequest(t, server, "/api/dispatch-ws", node.ID)
	require.Equal(t, http.StatusTeapot, status, body)
	assert.True(t, dispatched.Load())
	assert.False(t, original.Load())
	assert.Zero(t, fixture.fake.proxyRequests.Load())

	// The same registry and classification keep a legacy agent on the proxy.
	fixture.fake.setMode(fakeLegacy)
	agentnode.ResetInfoCache()
	dispatched.Store(false)
	original.Store(false)
	sendNodeRequest(t, server, "/api/dispatch-ws", node.ID)
	assert.False(t, dispatched.Load())
	assert.False(t, original.Load())
}
