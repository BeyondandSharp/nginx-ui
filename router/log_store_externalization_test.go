//go:build unembed

package router

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	nginxlog "github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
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

// logStoreTestEnvironment is the file-backed controller database, the app.ini
// the daemon reads and the log file it indexes. The daemon runs in its own
// process, so the shared in-memory test database would not be visible to it.
// logStoreCryptoSecret is the crypto key both the core test process and the
// daemon read, so an encrypted user column written by the test is readable by
// the artifact.
const logStoreCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

type logStoreTestEnvironment struct {
	user     *model.User
	token    string
	confPath string
	dbPath   string
	logPath  string
}

func setupLogStoreExternalization(t *testing.T) *logStoreTestEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalDemo := settings.NodeSettings.Demo
	originalCryptoSecret := settings.CryptoSettings.Secret
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.NodeSettings.Demo = originalDemo
		settings.CryptoSettings.Secret = originalCryptoSecret
		model.Use(nil)
	})
	cSettings.AppSettings.JwtSecret = "log-store-router-test-secret"
	settings.NodeSettings.Demo = false
	// The daemon restores the caller from the same row. Encrypted columns
	// (recovery codes) are serialized with the crypto secret, so the core test
	// process has to write them with the same key the daemon reads from app.ini.
	settings.CryptoSettings.Secret = logStoreCryptoSecret

	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	logDir := filepath.Join(dir, "logs")
	require.NoError(t, os.MkdirAll(nginxDir, 0o755))
	require.NoError(t, os.MkdirAll(logDir, 0o755))
	logPath := filepath.Join(logDir, "access.log")
	require.NoError(t, os.WriteFile(logPath, []byte(
		"127.0.0.1 - - [10/Oct/2025:13:55:36 +0800] \"GET /index.html HTTP/1.1\" 200 612 \"-\" \"curl/8.0\"\n",
	), 0o644))

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = log-store-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = logstore

[crypto]
Secret = `+logStoreCryptoSecret+`

[nginx]
ConfigDir      = `+nginxDir+`
AccessLogPath  = `+logPath+`
ErrorLogPath   = `+filepath.Join(logDir, "error.log")+`
LogDirWhiteList = `+logDir+`
PIDPath        = `+filepath.Join(dir, "nginx.pid")+`

[nginx_log]
IndexingEnabled          = true
IndexPath                = `+filepath.Join(dir, "log-index")+`
IncrementalIndexInterval = 60

[node]
Name = log-store-router-test
Demo = false
`), 0o644))

	// The core handler the runtime fallback calls uses the generic cosy layer,
	// so register the core models and open the database the kernel way. The
	// daemon opens the same file without registering the models first.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "logstore.db")))
	model.Use(database)
	query.Init(database)

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   "admin",
		Status: true,
	}
	require.NoError(t, database.Create(currentUser).Error)
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)

	cSettings.ConfPath = confPath
	InstallArtifactModule(t, "log-store")
	return &logStoreTestEnvironment{
		user: currentUser, token: payload.Token, confPath: confPath,
		dbPath: filepath.Join(dir, "logstore.db"), logPath: logPath,
	}
}

// logStoreRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be reused asynchronously.
func logStoreRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return logStoreNodeRequest(t, method, path, body, token, 0)
}

func logStoreNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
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
	if nodeID != 0 {
		request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

// logStoreRebuild rebuilds the index of the configured access log through the
// routed API and waits until the daemon has published the shard. This exercises
// the whole chain: core route -> guarded dispatch -> daemon action -> indexer ->
// searcher shard swap.
func logStoreRebuild(t *testing.T, env *logStoreTestEnvironment) {
	t.Helper()
	response := logStoreRequest(t, http.MethodPost, "/api/nginx_log/index/rebuild",
		[]byte(`{"path":`+quoteJSONValue(env.logPath)+`}`), env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "Index rebuild started")

	deadline := time.Now().Add(30 * time.Second)
	var last *httptest.ResponseRecorder
	for time.Now().Before(deadline) {
		last = logStoreRequest(t, http.MethodGet,
			"/api/nginx_log/preflight?log_path="+url.QueryEscape(env.logPath), nil, env.token)
		var payload struct {
			Available   bool   `json:"available"`
			IndexStatus string `json:"index_status"`
		}
		if last.Code == http.StatusOK && json.Unmarshal(last.Body.Bytes(), &payload) == nil &&
			payload.Available && payload.IndexStatus == "indexed" {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("log %s was not indexed in time: %s", env.logPath, last.Body.String())
}

func quoteJSONValue(value string) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(raw)
}

// logStoreInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func logStoreInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "log-store", "1.0.0", artifactModuleName("log-store"))
}

// logStoreSockets returns the daemon socket files under the module data root.
// The runtime keys the socket by module name and version.
func logStoreSockets(t *testing.T) []string {
	t.Helper()
	root := os.Getenv("NGINX_UI_MODULE_DATA_ROOT")
	require.NotEmpty(t, root, "the artifact fixture did not set the module data root")
	matches, err := filepath.Glob(filepath.Join(root, "log-store-*.sock"))
	require.NoError(t, err)
	return matches
}

func logStoreDaemonHealth(t *testing.T) map[string]any {
	t.Helper()
	sockets := logStoreSockets(t)
	require.Len(t, sockets, 1, "the log-store daemon socket is missing")
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", sockets[0])
			},
		},
	}
	response, err := client.Get("http://unix/healthz")
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	payload := make(map[string]any)
	require.NoError(t, json.NewDecoder(response.Body).Decode(&payload))
	return payload
}

func logStoreRouteHandlerString(t *testing.T, method, path string) string {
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

func logStoreNavigationPage(t *testing.T, token, pagePath string) (page *struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}, found bool) {
	t.Helper()
	response := logStoreRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []struct {
			Path    string `json:"path"`
			Module  string `json:"module"`
			Enabled bool   `json:"enabled"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == pagePath {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestLogStoreArtifactServesTheLogAPI proves the migrated log list, search,
// preflight and page routes are answered by the daemon process.
func TestLogStoreArtifactServesTheLogAPI(t *testing.T) {
	env := setupLogStoreExternalization(t)
	require.Equal(t, int64(0), nginxlog.ServicesInitCount(),
		"the core must not start the log service; the daemon owns it")

	logStoreRebuild(t, env)

	list := logStoreRequest(t, http.MethodGet, "/api/nginx_logs", nil, env.token)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var listPayload struct {
		Data []struct {
			Path        string `json:"path"`
			IndexStatus string `json:"index_status"`
		} `json:"data"`
		Summary struct {
			IndexedFiles int `json:"indexed_files"`
		} `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &listPayload))
	var listed bool
	for _, entry := range listPayload.Data {
		if entry.Path == env.logPath {
			listed = true
			require.Equal(t, "indexed", entry.IndexStatus)
		}
	}
	require.True(t, listed, "the artifact must list the configured access log")
	require.Equal(t, 1, listPayload.Summary.IndexedFiles)

	search := logStoreRequest(t, http.MethodPost, "/api/nginx_log/search",
		[]byte(`{"log_path":`+quoteJSONValue(env.logPath)+`,"limit":10}`), env.token)
	require.Equal(t, http.StatusOK, search.Code, search.Body.String())
	var searchPayload struct {
		Entries []map[string]any `json:"entries"`
		Total   uint64           `json:"total"`
	}
	require.NoError(t, json.Unmarshal(search.Body.Bytes(), &searchPayload))
	require.GreaterOrEqual(t, searchPayload.Total, uint64(1), "the indexed document must be searchable")

	preflight := logStoreRequest(t, http.MethodGet,
		"/api/nginx_log/preflight?log_path="+url.QueryEscape(env.logPath), nil, env.token)
	require.Equal(t, http.StatusOK, preflight.Code, preflight.Body.String())
	require.Contains(t, preflight.Body.String(), `"index_status":"indexed"`)

	page := logStoreRequest(t, http.MethodPost, "/api/nginx_log/page",
		[]byte(`{"type":"access","path":`+quoteJSONValue(env.logPath)+`}`), env.token)
	require.Equal(t, http.StatusOK, page.Code, page.Body.String())
	require.Contains(t, page.Body.String(), "GET /index.html")

	status := logStoreRequest(t, http.MethodGet, "/api/nginx_log/settings/advanced_indexing/status", nil, env.token)
	require.Equal(t, http.StatusOK, status.Code, status.Body.String())
	require.Contains(t, status.Body.String(), `"enabled":true`)
}

// TestLogStoreRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated log prefix.
func TestLogStoreRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupLogStoreExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/nginx_logs"},
			{http.MethodPost, "/api/nginx_log/search"},
			{http.MethodGet, "/api/nginx_log/preflight"},
			{http.MethodPost, "/api/nginx_log/index/rebuild"},
		} {
			response := logStoreRequest(t, target.method, target.path, []byte(`{}`), token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestLogStoreMutatingRoutesKeepTheSecureSessionGate pins the step-up gate the
// builtin routes had. A caller whose account requires a secure session reaches
// the read routes but not rebuild or the advanced-indexing switches.
func TestLogStoreMutatingRoutesKeepTheSecureSessionGate(t *testing.T) {
	env := setupLogStoreExternalization(t)
	require.NoError(t, model.UseDB().Model(env.user).Update("otp_secret", []byte("otp-enabled")).Error)
	env.user.OTPSecret = []byte("otp-enabled")
	payload, err := internaluser.GenerateJWT(env.user)
	require.NoError(t, err)

	for _, path := range []string{
		"/api/nginx_log/index/rebuild",
		"/api/nginx_log/settings/advanced_indexing/enable",
		"/api/nginx_log/settings/advanced_indexing/disable",
	} {
		response := logStoreRequest(t, http.MethodPost, path, []byte(`{}`), payload.Token)
		require.Equal(t, http.StatusUnauthorized, response.Code, "%s: %s", path, response.Body.String())
		require.Contains(t, response.Body.String(), "Secure Session")
	}

	// Reads stay available without the step-up.
	response := logStoreRequest(t, http.MethodGet, "/api/nginx_logs", nil, payload.Token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
}

// TestLogStoreRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core handler, while a local full core dispatches to the
// daemon artifact.
func TestLogStoreRouteHandlerSelectsWhoServes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name        string
		node        *model.Node
		wantRuntime bool
	}{
		{name: "local full core", node: nil, wantRuntime: false},
		{name: "runtime node", node: &model.Node{Kind: model.NodeKindRuntime}, wantRuntime: true},
		{name: "full node", node: &model.Node{Kind: model.NodeKindFull}, wantRuntime: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runtimeServed, artifactServed := false, false
			handler := logStoreRouteHandler(
				func(*gin.Context) { runtimeServed = true },
				func(*gin.Context) { artifactServed = true },
			)
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest(http.MethodGet, "/api/nginx_logs", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// TestLogStoreRuntimeNodeUsesTheCoreHandler proves a runtime node keeps the
// pre-migration controller-served list. The core handler reads through the
// node's log-display module; the unreachable agent answers 502, while the
// artifact would have returned the controller's own log data.
func TestLogStoreRuntimeNodeUsesTheCoreHandler(t *testing.T) {
	env := setupLogStoreExternalization(t)
	node := &model.Node{
		Name:    "log-store-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)

	response := logStoreNodeRequest(t, http.MethodGet, "/api/nginx_logs", nil, env.token, node.ID)
	require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())

	// The indexing mutations keep the runtime-page refusal they had as builtin
	// routes, so they never dispatch the controller's own index for a node.
	rebuild := logStoreNodeRequest(t, http.MethodPost, "/api/nginx_log/index/rebuild", []byte(`{}`), env.token, node.ID)
	require.Equal(t, http.StatusConflict, rebuild.Code, rebuild.Body.String())
}

// TestLogStoreWebSocketAndPublicRoutesStayCoreOwned pins the route ownership:
// the streaming WebSocket and the public geo boundary route are registered
// explicitly in router/routers.go, are not claimed from the artifact, and
// survive an uninstall.
func TestLogStoreWebSocketAndPublicRoutesStayCoreOwned(t *testing.T) {
	setupLogStoreExternalization(t)
	require.Contains(t, logStoreRouteHandlerString(t, http.MethodGet, "/api/nginx_log"), "Log")
	require.Contains(t, logStoreRouteHandlerString(t, http.MethodGet, "/api/nginx_log/geo/boundary/:filename"), "GetGeoBoundaryFile")

	UninstallArtifactModule(t, "log-store")
	require.Contains(t, logStoreRouteHandlerString(t, http.MethodGet, "/api/nginx_log"), "Log")
	require.Contains(t, logStoreRouteHandlerString(t, http.MethodGet, "/api/nginx_log/geo/boundary/:filename"), "GetGeoBoundaryFile")

	InstallArtifactModule(t, "log-store")
}

// TestLogStoreModuleIsListedAsAnExternalModule checks the manifest, the page
// attribution and that no compiled log-store builtin remains.
func TestLogStoreModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupLogStoreExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "log-store", module.Manifest().Name, "log-store is still compiled into the core")
	}

	response := logStoreRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Runtime          string            `json:"runtime"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
				CapabilityScopes map[string]string `json:"capability_scopes"`
				Features         []string          `json:"features"`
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
		if plugin.Manifest.Name != "log-store" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "log-store is still a builtin")
		require.Equal(t, "daemon", plugin.Manifest.Runtime)
		require.Equal(t, []string{"http"}, plugin.Manifest.Permissions)
		require.Equal(t, []string{"logs"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"files", "settings"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["files"])
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["settings"])
		require.Empty(t, plugin.Manifest.Features, "the log page feature belongs to log-management")
		require.Empty(t, plugin.Manifest.Pages, "the log page belongs to log-management")
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.Contains(t, prefixes, "/api/nginx_log")
		require.Contains(t, prefixes, "/api/nginx_logs")
	}
	require.True(t, found, "the log-store artifact is not registered")

	// The /nginx_log page stays attributed to the built-in log-management
	// module even though the service behind it is an artifact.
	page, found := logStoreNavigationPage(t, env.token, "/nginx_log")
	require.True(t, found, "the log page is missing from the navigation")
	require.Equal(t, "log-management", page.Module)
	require.True(t, page.Enabled)
}

// TestLogStoreModuleLifecycle covers disable, enable, remove, purge and
// reinstall. The daemon serves the migrated prefix; a missing artifact is a 404
// rather than a fallback to a compiled handler, and an uninstall really stops
// the process and removes its files.
func TestLogStoreModuleLifecycle(t *testing.T) {
	env := setupLogStoreExternalization(t)
	status := func() int {
		return logStoreRequest(t, http.MethodGet, "/api/nginx_logs", nil, env.token).Code
	}
	schemaBefore := schemaSnapshotForTest(t, env.dbPath)

	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, logStoreInstalledArtifact(t))
	require.Len(t, logStoreSockets(t), 1, "installing the artifact must start the daemon")
	health := logStoreDaemonHealth(t)
	require.Equal(t, true, health["ok"])
	require.Equal(t, "daemon", health["runtime"])
	require.Equal(t, true, health["services"], "the daemon must own the log service")
	require.Equal(t, true, health["scheduler"], "the daemon must own the incremental indexing scheduler")
	require.GreaterOrEqual(t, health["service_init_count"].(float64), float64(1))
	require.Equal(t, int64(0), nginxlog.ServicesInitCount(),
		"the core process must not start the log service")

	response := logStoreRequest(t, http.MethodPost, "/api/plugins/log-store/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, logStoreInstalledArtifact(t), "disabling a module must keep its artifact")
	require.Empty(t, logStoreSockets(t), "disabling the daemon must remove its socket")

	response = logStoreRequest(t, http.MethodPost, "/api/plugins/log-store/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())
	require.Len(t, logStoreSockets(t), 1)

	response = logStoreRequest(t, http.MethodDelete, "/api/plugins/log-store", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, logStoreInstalledArtifact(t), "uninstalling a module must remove its artifact")
	require.Empty(t, logStoreSockets(t), "uninstalling the module must stop and reap the daemon")
	_, found := logStoreNavigationPage(t, env.token, "/nginx_log")
	require.True(t, found, "the log-management page survives a log-store uninstall")
	require.Equal(t, schemaBefore, schemaSnapshotForTest(t, env.dbPath),
		"uninstall and reinstall must not migrate the core schema")
	// The WebSocket and the public geo boundary route remain core-owned.
	require.Contains(t, logStoreRouteHandlerString(t, http.MethodGet, "/api/nginx_log"), "Log")
	require.Contains(t, logStoreRouteHandlerString(t, http.MethodGet, "/api/nginx_log/geo/boundary/:filename"), "GetGeoBoundaryFile")

	InstallArtifactModule(t, "log-store")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, logStoreInstalledArtifact(t))
	require.Len(t, logStoreSockets(t), 1)
	require.Equal(t, schemaBefore, schemaSnapshotForTest(t, env.dbPath),
		"the daemon must not migrate the core schema on reinstall")

	response = logStoreRequest(t, http.MethodDelete, "/api/plugins/log-store?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, logStoreInstalledArtifact(t), "purging a module must remove its artifact")
	require.Empty(t, logStoreSockets(t))

	InstallArtifactModule(t, "log-store")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, logStoreInstalledArtifact(t))
}

// schemaSnapshotForTest returns the table definitions of the core database. The
// daemon opens the same file from its own process, so an unchanged snapshot
// proves it did not run the core AutoMigrate pass.
func schemaSnapshotForTest(t *testing.T, path string) []string {
	t.Helper()
	database := model.UseDB()
	require.NotNil(t, database)
	rows, err := database.Raw("SELECT name, COALESCE(sql, '') AS sql FROM sqlite_master WHERE type = 'table' ORDER BY name").Rows()
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	snapshot := make([]string, 0)
	for rows.Next() {
		var name, definition string
		require.NoError(t, rows.Scan(&name, &definition))
		snapshot = append(snapshot, name+"\n"+definition)
	}
	require.NoError(t, rows.Err())
	return snapshot
}
