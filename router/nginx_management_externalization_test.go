//go:build unembed

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

// nginxManagementTestEnvironment bundles the file-backed controller database,
// the app.ini the artifact reads and the seeded site configuration row.
type nginxManagementTestEnvironment struct {
	user     *model.User
	token    string
	confPath string
	siteName string
}

// setupNginxManagementExternalization prepares a file-backed database because
// the controller artifact opens the controller database from its own process;
// the shared in-memory test database is not visible across processes. app.ini
// carries the same database name and nginx directory, so the artifact resolves
// both the way the kernel does.
//
// The nginx-management HTTP surface is served by the nginx-management-node
// module, which the local full core runs as its local node (node key 0). The
// setup therefore installs that node module as well: the record and file
// requests below travel through the real handlers in a worker process whose
// database is <NGINX_UI_MODULE_DATA_ROOT>/0/nginx-management.db. The controller
// artifact is still installed because the module manager and navigation tests
// pin its manifest and pages; dispatch never routes to it.
func setupNginxManagementExternalization(t *testing.T) *nginxManagementTestEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalDemo := settings.NodeSettings.Demo
	originalWhitelist := settings.AuthSettings.IPWhiteList
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalConfigDir := settings.NginxSettings.ConfigDir
	originalAccessLogPath := settings.NginxSettings.AccessLogPath
	originalErrorLogPath := settings.NginxSettings.ErrorLogPath
	originalPIDPath := settings.NginxSettings.PIDPath
	originalTestCmd := settings.NginxSettings.TestConfigCmd
	originalReloadCmd := settings.NginxSettings.ReloadCmd
	originalRestartCmd := settings.NginxSettings.RestartCmd
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.NodeSettings.Demo = originalDemo
		settings.AuthSettings.IPWhiteList = originalWhitelist
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NginxSettings.ConfigDir = originalConfigDir
		settings.NginxSettings.AccessLogPath = originalAccessLogPath
		settings.NginxSettings.ErrorLogPath = originalErrorLogPath
		settings.NginxSettings.PIDPath = originalPIDPath
		settings.NginxSettings.TestConfigCmd = originalTestCmd
		settings.NginxSettings.ReloadCmd = originalReloadCmd
		settings.NginxSettings.RestartCmd = originalRestartCmd
		model.Use(nil)
		// The host is process-wide and a previous test may have built it
		// against another throwaway database. Drop it so this setup installs
		// the artifact against the controls of its own test.
		plugins.ResetHostForTest()
	})
	plugins.ResetHostForTest()
	cSettings.AppSettings.JwtSecret = "nginx-management-router-test-secret"
	settings.NodeSettings.Demo = false
	settings.AuthSettings.IPWhiteList = nil
	settings.CryptoSettings.Secret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	settings.NginxSettings.ConfigDir = nginxDir
	settings.NginxSettings.AccessLogPath = filepath.Join(nginxDir, "access.log")
	settings.NginxSettings.ErrorLogPath = filepath.Join(nginxDir, "error.log")
	settings.NginxSettings.PIDPath = filepath.Join(dir, "nginx.pid")
	settings.NginxSettings.TestConfigCmd = "true"
	settings.NginxSettings.ReloadCmd = "true"
	settings.NginxSettings.RestartCmd = "true"
	for _, sub := range []string{
		"sites-available", "sites-enabled", "streams-available", "streams-enabled",
		"snippets", "conf.d",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, sub), 0o755))
	}
	write := func(name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(nginxDir, name), []byte(content), 0o644))
	}
	write("sites-available/artifact.example.com", "server {\n    listen 80;\n    server_name artifact.example.com;\n}\n")
	write("streams-available/artifact-stream.conf", "server {\n    listen 9000;\n    proxy_pass 127.0.0.1:8080;\n}\n")
	write("snippets/artifact.conf", "# artifact snippet\n")
	write("conf.d/upstream-artifact.conf", "upstream artifact { server 127.0.0.1:8080; }\n")
	write("nginx.conf", "events {}\nhttp {\n    include sites-enabled/*;\n}\n")
	require.NoError(t, os.Symlink("../sites-available/artifact.example.com",
		filepath.Join(nginxDir, "sites-enabled", "artifact.example.com")))
	require.NoError(t, os.Symlink("../streams-available/artifact-stream.conf",
		filepath.Join(nginxDir, "streams-enabled", "artifact-stream.conf")))

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = nginx-management-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = nginxmanagement

[crypto]
Secret = 4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8

[nginx]
ConfigDir     = `+nginxDir+`
AccessLogPath = `+filepath.Join(nginxDir, "access.log")+`
ErrorLogPath  = `+filepath.Join(nginxDir, "error.log")+`
PIDPath       = `+filepath.Join(dir, "nginx.pid")+`
TestConfigCmd = true
ReloadCmd     = true
RestartCmd    = true

[node]
Name = nginx-management-router-test
Demo = false
`), 0o644))

	// The core handler the runtime fallback calls reads the generic cosy layer,
	// which needs the core models registered and the process-wide database
	// initialized. The artifact opens the same file.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "nginxmanagement.db")))
	model.Use(database)
	query.Init(database)

	currentUser := &model.User{
		Model:     model.Model{ID: 1},
		Name:      "admin",
		Status:    true,
		OTPSecret: []byte("nginx-management-otp-enabled"),
	}
	require.NoError(t, database.Create(currentUser).Error)
	require.NoError(t, database.Create(&model.SiteConfig{
		Model: model.Model{ID: 1}, SiteKey: "artifact.example.com|http://artifact.example.com",
		SiteName: "artifact.example.com", Host: "artifact.example.com", Port: 80,
		Scheme: "http", DisplayURL: "http://artifact.example.com",
		HealthCheckEnabled: true,
	}).Error)

	cSettings.ConfPath = confPath
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	// Install the node module first: it builds the local host with the module
	// and data roots this fixture sets, and the controller artifact install
	// below reuses that host.
	InstallNginxManagementNodeModule(t)
	InstallArtifactModule(t, "nginx-management")
	return &nginxManagementTestEnvironment{
		user: currentUser, token: payload.Token, confPath: confPath, siteName: "artifact.example.com",
	}
}

// nginxManagementRequest re-initializes the router for every call, like the
// other artifact matrices, so a pooled Gin context cannot be reused
// asynchronously.
func nginxManagementRequest(t *testing.T, method, path string, body []byte, token, session string) *httptest.ResponseRecorder {
	t.Helper()
	return nginxManagementNodeRequest(t, method, path, body, token, session, 0)
}

func nginxManagementNodeRequest(t *testing.T, method, path string, body []byte, token, session string, nodeID uint64) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		request.Header.Set("X-Secure-Session-ID", session)
	}
	if nodeID != 0 {
		request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

// TestNginxManagementArtifactServesTheManagementAPI proves the migrated site,
// stream, snippet, configuration, template, upstream and ingress reads are
// answered by the local node module (or, for the core-owned ingress reads, by
// the core handler).
func TestNginxManagementArtifactServesTheManagementAPI(t *testing.T) {
	env := setupNginxManagementExternalization(t)

	for _, target := range []struct {
		path string
		want string
	}{
		{path: "/api/sites", want: env.siteName},
		{path: "/api/streams", want: "artifact-stream.conf"},
		{path: "/api/snippets", want: "artifact.conf"},
		{path: "/api/configs", want: "nginx.conf"},
		{path: "/api/config?path=nginx.conf", want: "events {}"},
		{path: "/api/upstreams", want: `"artifact"`},
		{path: "/api/templates/blocks", want: `"data"`},
		{path: "/api/upstream/health_check/status", want: `"enabled"`},
	} {
		response := nginxManagementRequest(t, http.MethodGet, target.path, nil, env.token, "")
		require.Equal(t, http.StatusOK, response.Code, "%s: %s", target.path, response.Body.String())
		require.Contains(t, response.Body.String(), target.want, target.path)
	}

	ingresses := nginxManagementRequest(t, http.MethodGet, "/api/ingresses", nil, env.token, "")
	require.Equal(t, http.StatusOK, ingresses.Code, ingresses.Body.String())
	require.Contains(t, ingresses.Body.String(), `"data"`)
}

// TestNginxManagementRoutesRejectAnonymousAndInvalidTokens keeps the
// authentication boundary of the migrated management prefixes.
func TestNginxManagementRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupNginxManagementExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/sites"},
			{http.MethodGet, "/api/streams"},
			{http.MethodGet, "/api/snippets"},
			{http.MethodGet, "/api/configs"},
			{http.MethodGet, "/api/upstreams"},
			{http.MethodGet, "/api/ingresses"},
			{http.MethodPost, "/api/snippets"},
			{http.MethodPost, "/api/site_import"},
			{http.MethodPut, "/api/ingresses"},
		} {
			response := nginxManagementRequest(t, target.method, target.path, nil, token, "")
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestNginxManagementMutationGatesRunBeforeTheNodeModule proves the core still
// applies the builtin secure-session and demo gates before dispatching a
// mutation to the node module.
func TestNginxManagementMutationGatesRunBeforeTheNodeModule(t *testing.T) {
	env := setupNginxManagementExternalization(t)

	// The seeded user has OTP enabled, so the mutation needs a verified secure
	// session. A module handler would update the row; the gate must stop the
	// request first.
	body := []byte(`{
		"health_check_enabled": true,
		"check_interval": 30,
		"timeout": 5,
		"max_redirects": 0,
		"follow_redirects": false,
		"check_favicon": false,
		"health_check_config": {"protocol": "http", "method": "GET", "path": "/", "expected_status": [200]}
	}`)
	unauthorized := nginxManagementRequest(t, http.MethodPost, "/api/site_navigation/health_check/1", body, env.token, "")
	require.Equal(t, http.StatusUnauthorized, unauthorized.Code, unauthorized.Body.String())
	require.Contains(t, unauthorized.Body.String(), "Secure Session ID is empty")

	session := internaluser.SetSecureSessionID(env.user.ID)
	authorized := nginxManagementRequest(t, http.MethodPost, "/api/site_navigation/health_check/1", body, env.token, session)
	require.Equal(t, http.StatusOK, authorized.Code, authorized.Body.String())

	// A demo instance refuses the same route even with a secure session; the
	// refusal runs before the dispatch, so the module cannot bypass it.
	settings.NodeSettings.Demo = true
	blocked := nginxManagementRequest(t, http.MethodPost, "/api/site_navigation/health_check/1", body, env.token, session)
	require.Contains(t, blocked.Body.String(), "disabled in demo mode")
}

// TestNginxManagementNodeRouteSelectsWhoServes pins the wrapper selection: a
// route the node module owns is forwarded to the local node module, while a
// route the module does not own (certificate import) runs its core handler
// without asking the module host.
func TestNginxManagementNodeRouteSelectsWhoServes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	original := defaultNginxManagementNodeDispatcher
	t.Cleanup(func() { defaultNginxManagementNodeDispatcher = original })
	recorder := &dispatchRecorder{status: installedStatus(), statusOK: true}
	defaultNginxManagementNodeDispatcher = &nginxManagementNodeDispatcher{
		run:    recorder.exec,
		status: recorder.readStatus,
	}

	serve := func(pattern, requestPath string) (*httptest.ResponseRecorder, *int) {
		gin.SetMode(gin.TestMode)
		engine := gin.New()
		coreCalls := 0
		engine.POST(pattern, nginxManagementNodeRoute(func(*gin.Context) { coreCalls++ }))
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, requestPath, nil))
		return response, &coreCalls
	}

	// A record/file route is owned by the node module: the core handler stays
	// untouched and the action is forwarded to the local node (node key 0).
	response, coreCalls := serve("/api/sites/:name", "/api/sites/example.com")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Zero(t, *coreCalls)
	require.Equal(t, 1, recorder.runs)
	require.Equal(t, nodeseed.ActionHTTP, recorder.action)
	require.Equal(t, "0", recorder.params[0]["node_key"])

	// Certificate import is registered behind the same wrapper but stays
	// controller-side, so it must run the core handler and never start a module
	// action.
	response, coreCalls = serve("/api/certificate_import", "/api/certificate_import")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, 1, *coreCalls)
	require.Equal(t, 1, recorder.runs, "a core-owned route must not reach the module")
}

// TestNginxManagementRuntimeNodeDispatchPolicy pins the no-fallback dispatch
// policy: the local full core is served by the local node module (node key 0),
// and a runtime node without that module answers 409 unconditionally. There is
// no strict-policy environment escape and no fallback to the controller
// database or the controller artifact.
func TestNginxManagementRuntimeNodeDispatchPolicy(t *testing.T) {
	env := setupNginxManagementExternalization(t)
	node := &model.Node{
		Name: "nginx-management-runtime-agent", URL: "http://127.0.0.1:1",
		Kind: model.NodeKindRuntime, Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)

	// The local full core is the local node: the node module answers with the
	// real handlers, and the controller artifact plays no part.
	local := nginxManagementRequest(t, http.MethodGet, "/api/sites/"+env.siteName, nil, env.token, "")
	require.Equal(t, http.StatusOK, local.Code, local.Body.String())
	require.Contains(t, local.Body.String(), env.siteName)

	// A leftover strict flag must not restore the removed controller fallback.
	t.Setenv("NGINX_UI_NGINX_MGMT_NODE_STRICT", "0")
	runtimeResponse := nginxManagementNodeRequest(t, http.MethodGet, "/api/sites/"+env.siteName, nil, env.token, "", node.ID)
	require.Equal(t, http.StatusConflict, runtimeResponse.Code, runtimeResponse.Body.String())
	require.Contains(t, runtimeResponse.Body.String(), nodeseed.ModuleName)
	require.Contains(t, runtimeResponse.Body.String(), "not installed, enabled or active")
	require.NotContains(t, runtimeResponse.Body.String(), "site is not deployed to this node",
		"a runtime node without the module must not fall back to the controller handler")

	// The refused runtime request does not disturb the local node.
	local = nginxManagementRequest(t, http.MethodGet, "/api/sites/"+env.siteName, nil, env.token, "")
	require.Equal(t, http.StatusOK, local.Code, local.Body.String())
	require.Contains(t, local.Body.String(), env.siteName)
}

// TestNginxManagementLocalNodeModuleLifecycle covers the module the dispatcher
// installs for the local node: disabling it makes the owned routes answer 409
// with the module message, an uninstall self-heals from the bundled artifact,
// and a missing bundled artifact leaves the same routes unavailable instead of
// falling back to the controller database.
func TestNginxManagementLocalNodeModuleLifecycle(t *testing.T) {
	env := setupNginxManagementExternalization(t)
	session := internaluser.SetSecureSessionID(env.user.ID)
	status := func() *httptest.ResponseRecorder {
		return nginxManagementRequest(t, http.MethodGet, "/api/sites", nil, env.token, "")
	}

	require.Equal(t, http.StatusOK, status().Code)
	installed := nginxManagementNodeInstalledArtifact(t)
	require.FileExists(t, installed)

	// A disabled module keeps its artifact but makes the module-owned surface
	// unavailable. The dispatcher neither falls back nor re-enables a
	// non-builtin module.
	response := nginxManagementRequest(t, http.MethodPost, "/api/plugins/nginx-management-node/disable", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	disabled := status()
	require.Equal(t, http.StatusConflict, disabled.Code, disabled.Body.String())
	require.Contains(t, disabled.Body.String(), nodeseed.ModuleName)
	require.Contains(t, disabled.Body.String(), "not installed, enabled or active")
	require.FileExists(t, installed, "disabling a module must keep its artifact")

	response = nginxManagementRequest(t, http.MethodPost, "/api/plugins/nginx-management-node/enable", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status().Code)

	// Removing the module drops the installed artifact; the next request
	// reinstalls it from the bundled artifact before serving.
	response = nginxManagementRequest(t, http.MethodDelete, "/api/plugins/nginx-management-node", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoFileExists(t, installed, "uninstalling a module must remove its artifact")
	require.Equal(t, http.StatusOK, status().Code)
	require.FileExists(t, installed, "the bundled artifact is reinstalled on first use")

	// Without the bundled artifact the module cannot be installed, so the
	// owned routes answer 409 instead of reaching the controller tables.
	bundled := filepath.Join(artifactModulesDir(t), runtime.GOOS+"-"+runtime.GOARCH, nginxManagementNodeArtifact)
	require.FileExists(t, bundled)
	hidden := bundled + ".hidden"
	require.NoError(t, os.Rename(bundled, hidden))
	t.Cleanup(func() {
		if _, err := os.Stat(hidden); err == nil {
			require.NoError(t, os.Rename(hidden, bundled))
		}
		defaultNginxManagementNodeDispatcher.clearEnsureFailure(0)
	})
	response = nginxManagementRequest(t, http.MethodDelete, "/api/plugins/nginx-management-node", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	unavailable := status()
	require.Equal(t, http.StatusConflict, unavailable.Code, unavailable.Body.String())
	require.Contains(t, unavailable.Body.String(), nodeseed.ModuleName)
	require.Contains(t, unavailable.Body.String(), "not installed, enabled or active")

	// Restoring the artifact lets the next request install the module instead
	// of staying unavailable behind the failed-install backoff.
	require.NoError(t, os.Rename(hidden, bundled))
	defaultNginxManagementNodeDispatcher.clearEnsureFailure(0)
	require.Equal(t, http.StatusOK, status().Code)
	require.FileExists(t, installed)
}

// TestNginxManagementWebSocketsAndStatefulRoutesStayCoreOwned pins the routes
// the manifest does not claim: the WebSocket feeds, the site-navigation reads
// and the upstream availability snapshot. They are registered in
// router/routers.go and survive an uninstall.
func TestNginxManagementWebSocketsAndStatefulRoutesStayCoreOwned(t *testing.T) {
	setupNginxManagementExternalization(t)

	coreRoutes := map[string]string{
		"GET /api/site_navigation_ws":       "SiteNavigationWebSocket",
		"GET /api/sites/:name/https":        "EnableSiteHTTPS",
		"GET /api/upstream/availability_ws": "AvailabilityWebSocket",
		"GET /api/site_navigation":          "sites.GetSiteNavigation",
		"GET /api/upstream/availability":    "upstream.GetAvailability",
		"GET /api/upstream/sockets":         "upstream.GetSocketList",
		"PUT /api/ingresses/:name":          "ingress.PutIngress",
	}
	for route, want := range coreRoutes {
		parts := strings.SplitN(route, " ", 2)
		handler := nginxManagementRouteHandlerString(t, parts[0], parts[1])
		require.Contains(t, handler, want, "%s must stay core-owned", route)
		require.NotContains(t, handler, "nginxManagementNodeRoute", "%s must not dispatch to the node module", route)
	}

	// The HTTPS onboarding WebSocket keeps its caller gates.
	chain := nginxManagementRouteHandlerNames(t, http.MethodGet, "/api/sites/:name/https", "/api/sites/artifact.example.com/https")
	require.Contains(t, chain, "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1")
	require.Contains(t, chain, "github.com/0xJacky/Nginx-UI/internal/middleware.RejectInDemo.func1")

	UninstallArtifactModule(t, "nginx-management")
	require.Contains(t, nginxManagementRouteHandlerString(t, http.MethodGet, "/api/site_navigation_ws"), "SiteNavigationWebSocket")
	require.Contains(t, nginxManagementRouteHandlerString(t, http.MethodGet, "/api/upstream/availability_ws"), "AvailabilityWebSocket")
	require.Contains(t, nginxManagementRouteHandlerString(t, http.MethodGet, "/api/sites/:name/https"), "EnableSiteHTTPS")

	InstallArtifactModule(t, "nginx-management")
}

// TestNginxManagementArtifactRoutesKeepTheBuiltinGates audits the explicit core
// registration: every artifact route dispatch stays behind the wrapper, and
// the mutations keep the secure-session (and demo) gates the builtin mounted.
func TestNginxManagementArtifactRoutesKeepTheBuiltinGates(t *testing.T) {
	setupNginxManagementExternalization(t)
	mutations := []struct {
		method      string
		path        string
		requestPath string
		demo        bool
	}{
		{http.MethodPost, "/api/snippets", "/api/snippets", false},
		{http.MethodPost, "/api/sites/:name", "/api/sites/artifact.example.com", false},
		{http.MethodDelete, "/api/sites/:name", "/api/sites/artifact.example.com", false},
		{http.MethodPost, "/api/streams/:name", "/api/streams/artifact-stream.conf", false},
		{http.MethodPost, "/api/configs", "/api/configs", false},
		{http.MethodPost, "/api/access_lists/:id", "/api/access_lists/1", false},
		{http.MethodPut, "/api/upstream/socket/:socket", "/api/upstream/socket/127.0.0.1:8080", false},
		{http.MethodPost, "/api/site_navigation/test_health_check/:id", "/api/site_navigation/test_health_check/1", true},
		{http.MethodPost, "/api/site_navigation/health_check/:id", "/api/site_navigation/health_check/1", true},
	}
	for _, target := range mutations {
		names := nginxManagementRouteHandlerNames(t, target.method, target.path, target.requestPath)
		require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1",
			"%s %s lost its secure-session gate", target.method, target.path)
		require.Contains(t, strings.Join(names, ","), "nginxManagementNodeRoute",
			"%s %s is not selected by the node-dispatch wrapper", target.method, target.path)
		if target.demo {
			require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RejectInDemo.func1",
				"%s %s lost its demo refusal", target.method, target.path)
		}
	}
}

// nginxManagementRouteHandlerString returns the last handler of one registered
// route.
func nginxManagementRouteHandlerString(t *testing.T, method, path string) string {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	for _, route := range cosyRouter.GetEngine().Routes() {
		if route.Method == method && route.Path == path {
			return route.Handler
		}
	}
	return ""
}

// nginxManagementRouteHandlerNames returns every handler in the chain of one
// route. A probe middleware registered before the router captures the chain
// without running the route itself.
func nginxManagementRouteHandlerNames(t *testing.T, method, path, requestPath string) []string {
	t.Helper()
	cosyRouter.Init()
	engine := cosyRouter.GetEngine()
	var names []string
	engine.Use(func(c *gin.Context) {
		if c.FullPath() == path {
			names = c.HandlerNames()
		}
		c.Next()
	})
	InitRouter()
	request := httptest.NewRequest(method, requestPath, nil)
	engine.ServeHTTP(httptest.NewRecorder(), request)
	return names
}

// TestNginxManagementModuleIsListedAsAnExternalModule checks the manifest, the
// page attribution and that no compiled nginx-management builtin remains.
func TestNginxManagementModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupNginxManagementExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "nginx-management", module.Manifest().Name, "nginx-management is still compiled into the core")
	}

	response := nginxManagementRequest(t, http.MethodGet, "/api/plugins", nil, env.token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Capabilities     []string          `json:"capabilities"`
				CapabilityScopes map[string]string `json:"capability_scopes"`
				Pages            []string          `json:"pages"`
				LegacyRoutes     []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
				Env map[string]string `json:"env"`
			} `json:"manifest"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	var found bool
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "nginx-management" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "nginx-management is still a builtin")
		require.Equal(t, []string{"http", "ui"}, plugin.Manifest.Permissions)
		require.Equal(t, []string{"files", "settings"}, plugin.Manifest.Capabilities)
		require.Equal(t, "node", plugin.Manifest.CapabilityScopes["files"])
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["settings"])
		require.Equal(t, []string{"/sites", "/snippets", "/streams", "/access-lists", "/config", "/upstream", "/ingresses"},
			plugin.Manifest.Pages)
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.Contains(t, prefixes, "/api/sites")
		require.Contains(t, prefixes, "/api/config")
		require.Contains(t, prefixes, "/api/upstreams")
		require.Contains(t, prefixes, "/api/ingresses")
	}
	require.True(t, found, "the nginx-management artifact is not registered")

	navigation := nginxManagementRequest(t, http.MethodGet, "/api/modules/navigation", nil, env.token, "")
	require.Equal(t, http.StatusOK, navigation.Code, navigation.Body.String())
	var pages struct {
		Pages []struct {
			Path    string `json:"path"`
			Module  string `json:"module"`
			Enabled bool   `json:"enabled"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(navigation.Body.Bytes(), &pages))
	var sitesPage bool
	for _, page := range pages.Pages {
		if page.Path == "/sites" {
			sitesPage = true
			require.Equal(t, "nginx-management", page.Module)
			require.True(t, page.Enabled)
		}
	}
	require.True(t, sitesPage, "the sites page is not attributed to the nginx-management artifact")
}

// nginxManagementInstalledArtifact returns the artifact file the host copied
// into its private plugin root. A remove must delete it, while a disable keeps
// it.
func nginxManagementInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "nginx-management", "1.0.0", artifactModuleName("nginx-management"))
}

// TestNginxManagementControllerArtifactLifecycle covers disable, enable,
// remove, purge and reinstall of the controller artifact. The artifact no
// longer serves the management API: the node module does, so the local routes
// keep answering 200 while the artifact lifecycle only affects the pages it
// still contributes to the navigation.
func TestNginxManagementControllerArtifactLifecycle(t *testing.T) {
	env := setupNginxManagementExternalization(t)
	session := internaluser.SetSecureSessionID(env.user.ID)
	status := func() int {
		return nginxManagementRequest(t, http.MethodGet, "/api/sites", nil, env.token, "").Code
	}
	navEnabled := func() (bool, bool) {
		response := nginxManagementRequest(t, http.MethodGet, "/api/modules/navigation", nil, env.token, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var pages struct {
			Pages []struct {
				Path    string `json:"path"`
				Enabled bool   `json:"enabled"`
			} `json:"pages"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &pages))
		for _, page := range pages.Pages {
			if page.Path == "/sites" {
				return true, page.Enabled
			}
		}
		return false, false
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, nginxManagementInstalledArtifact(t))

	response := nginxManagementRequest(t, http.MethodPost, "/api/plugins/nginx-management/disable", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status(),
		"the node module keeps serving the local node after the controller artifact is disabled")
	require.FileExists(t, nginxManagementInstalledArtifact(t), "disabling a module must keep its artifact")
	found, enabled := navEnabled()
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, enabled, "a disabled nginx-management module must hide its pages")

	response = nginxManagementRequest(t, http.MethodPost, "/api/plugins/nginx-management/enable", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = nginxManagementRequest(t, http.MethodDelete, "/api/plugins/nginx-management", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status(),
		"a removed controller artifact must not affect the node module dispatch")
	require.NoFileExists(t, nginxManagementInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = navEnabled()
	require.False(t, found, "removing the nginx-management module must hide its pages")
	// The core-owned WebSocket and stateful routes survive the removal.
	require.Contains(t, nginxManagementRouteHandlerString(t, http.MethodGet, "/api/site_navigation_ws"), "SiteNavigationWebSocket")

	InstallArtifactModule(t, "nginx-management")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, nginxManagementInstalledArtifact(t))
	found, enabled = navEnabled()
	require.True(t, found)
	require.True(t, enabled)

	response = nginxManagementRequest(t, http.MethodDelete, "/api/plugins/nginx-management?purge=true", nil, env.token, session)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())
	require.NoFileExists(t, nginxManagementInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "nginx-management")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, nginxManagementInstalledArtifact(t))
}
