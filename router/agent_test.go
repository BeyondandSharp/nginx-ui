//go:build unembed

package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// setupAgentRouterTest wires the agent router the way main.go does: agent
// mode on, sqlite backed models, and the global cosy engine initialized.
func setupAgentRouterTest(t *testing.T) string {
	t.Helper()

	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalNodeSecret := settings.NodeSettings.Secret
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		settings.NodeSettings.Secret = originalNodeSecret
		agentmode.Disable()
		model.Use(nil)
	})
	cSettings.AppSettings.JwtSecret = "agent-router-test-secret"
	settings.NodeSettings.Secret = "agent-router-node-secret"

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.User{}, &model.AuthToken{}, &model.Passkey{}, &model.Node{}))
	model.Use(database)
	query.SetDefault(database)

	admin := &model.User{Model: model.Model{ID: 1}, Name: "admin", Status: true}
	require.NoError(t, database.Create(admin).Error)
	payload, err := internaluser.GenerateJWT(admin)
	require.NoError(t, err)

	agentmode.Enable()
	cosyRouter.Init()
	InitAgentRouter()

	return payload.Token
}

func serveAgentRequest(method, target string, header map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	for name, value := range header {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(recorder, request)
	return recorder
}

func registeredAgentRoutes() map[string]bool {
	registered := make(map[string]bool)
	for _, route := range cosyRouter.GetEngine().Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	return registered
}

func TestAgentRouterServesNodeSideCapabilities(t *testing.T) {
	userJWT := setupAgentRouterTest(t)

	t.Run("healthz is public", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/healthz", nil)
		assert.Equal(t, http.StatusOK, recorder.Code)
	})

	t.Run("node credentials reach the node-side settings API", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/api/settings/server/name", map[string]string{
			"X-Node-Secret": settings.NodeSettings.Secret,
		})
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	})

	t.Run("geolite status is served", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/api/geolite/status", map[string]string{
			"X-Node-Secret": settings.NodeSettings.Secret,
		})
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	})

	t.Run("agent info reports the node-side capabilities", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/api/agent/info", map[string]string{
			"X-Node-Secret": settings.NodeSettings.Secret,
		})
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), `"agent_mode":true`)
		assert.Contains(t, recorder.Body.String(), `"agent_protocol":1`)
		for _, capability := range agentmode.Capabilities() {
			assert.Contains(t, recorder.Body.String(), `"`+capability+`"`)
		}
	})

	t.Run("agent information requires node credentials", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/api/agent/info", nil)
		assert.Equal(t, http.StatusForbidden, recorder.Code)
	})

	t.Run("a controller user JWT is refused", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/api/settings/server/name", map[string]string{
			"Authorization": userJWT,
		})
		assert.Equal(t, http.StatusForbidden, recorder.Code)
	})

	t.Run("nginx control is served", func(t *testing.T) {
		recorder := serveAgentRequest(http.MethodGet, "/api/nginx/status", map[string]string{
			"X-Node-Secret": settings.NodeSettings.Secret,
		})
		assert.NotEqual(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
		assert.NotEqual(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
	})

	// The agent now serves the node-side capabilities, so every one of these
	// routes must be registered on its engine.
	registered := registeredAgentRoutes()
	for _, route := range []string{
		"GET /api/certs",
		"GET /api/acme_users",
		"GET /api/dns_credentials",
		"GET /api/cert_deploy_targets",
		"GET /api/access_lists",
		"GET /api/blocklist_sources",
		"GET /api/dns/domains",
		"GET /api/ingresses",
		"GET /api/nginx_logs",
		"GET /api/upstream_discoveries",
		"GET /api/plugins",
		"GET /api/plugins/matrix",
		"GET /api/plugins/marketplace",
		"GET /api/auto_backup",
		"GET /api/namespaces",
		"GET /api/upgrade/release",
		"GET /api/geolite/status",
		"GET /api/self_check",
		"GET /api/default_site_template",
		"GET /api/templates/configs",
		"GET /api/templates/blocks",
		"POST /api/templates/quick_config",
		"GET /api/domain/:name/cert",
		"GET /api/nginx_log",
		"GET /api/upgrade/perform",
		"GET /api/geolite/download",
		"GET /api/self_check/websocket",
	} {
		t.Run("route is mounted: "+route, func(t *testing.T) {
			assert.True(t, registered[route], "route %s is not mounted on the agent router", route)
		})
	}

	// Controller-only features must stay off the agent router.
	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/login"},
		{http.MethodGet, "/api/users"},
		{http.MethodGet, "/api/install"},
		{http.MethodGet, "/api/service_tokens"},
		{http.MethodGet, "/api/licenses"},
		{http.MethodGet, "/api/notifications"},
		{http.MethodGet, "/api/external_notifies"},
		{http.MethodGet, "/api/host/setup/preview"},
		{http.MethodGet, "/api/llm/chat_models"},
		{http.MethodGet, "/api/icp_settings"},
	} {
		t.Run("controller-only route is not served: "+target.method+" "+target.path, func(t *testing.T) {
			recorder := serveAgentRequest(target.method, target.path, map[string]string{
				"X-Node-Secret": settings.NodeSettings.Secret,
			})
			assert.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
		})
	}
}
