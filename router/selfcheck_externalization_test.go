//go:build unembed

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
)

type selfcheckTestEnvironment struct {
	user       *model.User
	token      string
	queryToken string
}

// setupSelfCheckExternalization prepares the database and installs the
// selfcheck controller artifact through the same bundle the image ships.
func setupSelfCheckExternalization(t *testing.T) *selfcheckTestEnvironment {
	t.Helper()
	currentUser := setupRouterTestEnvironment(t)
	InstallArtifactModule(t, "selfcheck-controller")

	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	return &selfcheckTestEnvironment{
		user: currentUser, token: payload.Token,
		queryToken: queryToken(t, currentUser),
	}
}

// selfcheckRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be reused asynchronously.
func selfcheckRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return selfcheckNodeRequest(t, method, path, body, token, 0)
}

// selfcheckNodeRequest is selfcheckRequest for a request that selects a node by
// X-Node-ID, which is how the browser scopes a proxy call.
func selfcheckNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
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

// createSelfCheckRuntimeNode stores a minimal-agent node. It has no
// credential, so any agent call fails fast instead of reaching the network.
func createSelfCheckRuntimeNode(t *testing.T) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:    "selfcheck-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)
	return node
}

// TestSelfCheckRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core handler, while a local full core and a full-node
// context dispatch to the selfcheck artifact. The artifact handler never runs
// for a runtime node and the core handler never runs for a full node.
func TestSelfCheckRouteHandlerSelectsWhoServes(t *testing.T) {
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
		for _, path := range []string{"/api/self_check", "/api/self_check/timeout"} {
			t.Run(test.name+" "+path, func(t *testing.T) {
				runtimeServed, artifactServed := false, false
				handler := selfcheckRouteHandler(
					func(*gin.Context) { runtimeServed = true },
					func(*gin.Context) { artifactServed = true },
				)
				context, _ := gin.CreateTestContext(httptest.NewRecorder())
				context.Request = httptest.NewRequest(http.MethodGet, path, nil)
				if test.node != nil {
					nodecontext.Set(context, test.node)
				}
				handler(context)
				require.Equal(t, test.wantRuntime, runtimeServed)
				require.Equal(t, !test.wantRuntime, artifactServed)
			})
		}
	}
}

// TestSelfCheckThroughArtifact covers the migrated report endpoint. The artifact
// runs the in-process task set; a compiled fallback would answer the same
// payload, so the lifecycle test proves the artifact is required.
func TestSelfCheckThroughArtifact(t *testing.T) {
	env := setupSelfCheckExternalization(t)

	response := selfcheckRequest(t, http.MethodGet, "/api/self_check", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Header().Get("Content-Type"), "application/json")

	var reports []map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &reports), response.Body.String())
	require.NotEmpty(t, reports)
	for _, report := range reports {
		require.Contains(t, report, "key")
		require.Contains(t, report, "name")
		require.Contains(t, report, "status")
	}
}

// TestSelfCheckFixThroughArtifact keeps the pre-migration error shape for an
// unknown task: a cosy error with the self_check scope and code over a 500.
func TestSelfCheckFixThroughArtifact(t *testing.T) {
	env := setupSelfCheckExternalization(t)

	response := selfcheckRequest(t, http.MethodPost, "/api/self_check/missing-task/fix", nil, env.token)
	require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	var payload struct {
		Scope string `json:"scope"`
		Code  int32  `json:"code"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())
	require.Equal(t, "self_check", payload.Scope)
	require.Equal(t, int32(40400), payload.Code)
}

// TestSelfCheckRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated prefix.
func TestSelfCheckRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupSelfCheckExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, path := range []string{"/api/self_check", "/api/self_check/timeout"} {
			response := selfcheckRequest(t, http.MethodGet, path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
		response := selfcheckRequest(t, http.MethodPost, "/api/self_check/missing-task/fix", nil, token)
		require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	}

	// A runtime-node selection keeps its own authentication boundary.
	node := createSelfCheckRuntimeNode(t)
	response := selfcheckNodeRequest(t, http.MethodGet, "/api/self_check", nil, "", node.ID)
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

// selfcheckWebSocket dials the probe with the query token a browser sends,
// because a WebSocket handshake cannot carry an Authorization header.
func selfcheckWebSocket(t *testing.T, token string, nodeID uint64) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	server := httptest.NewServer(cosyRouter.GetEngine())
	t.Cleanup(server.Close)

	target := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/self_check/websocket?token=" + token
	header := http.Header{"Origin": []string{server.URL}}
	if nodeID != 0 {
		header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	return websocket.DefaultDialer.Dial(target, header)
}

// TestSelfCheckWebSocketProbeThroughArtifact covers the migrated probe frame.
func TestSelfCheckWebSocketProbeThroughArtifact(t *testing.T) {
	env := setupSelfCheckExternalization(t)
	conn, response, err := selfcheckWebSocket(t, env.queryToken, 0)
	require.NoError(t, err)
	if response != nil {
		defer response.Body.Close()
	}
	defer conn.Close()

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)))
	_, message, err := conn.ReadMessage()
	require.NoError(t, err)
	require.JSONEq(t, `{"message":"ok"}`, string(message))
}

// TestSelfCheckWebSocketRejectsInvalidTokens keeps the WebSocket authentication
// boundary; the handshake fails before the artifact process starts.
func TestSelfCheckWebSocketRejectsInvalidTokens(t *testing.T) {
	setupSelfCheckExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		conn, response, err := selfcheckWebSocket(t, token, 0)
		if conn != nil {
			_ = conn.Close()
		}
		require.Error(t, err)
		require.NotNil(t, response)
		require.Equal(t, http.StatusForbidden, response.StatusCode)
		_ = response.Body.Close()
	}
}

// TestRuntimeSelfCheckUsesCoreHandler proves the runtime fallback: a runtime
// node does not host the artifact, so the controller keeps the pre-migration
// handler. The GET answers 502 because the test agent has no credential, which
// is the proof the core handler ran instead of the artifact (200 with reports).
// Fixes stay rejected for runtime nodes, and the probe still upgrades.
func TestRuntimeSelfCheckUsesCoreHandler(t *testing.T) {
	env := setupSelfCheckExternalization(t)
	node := createSelfCheckRuntimeNode(t)

	response := selfcheckNodeRequest(t, http.MethodGet, "/api/self_check", nil, env.token, node.ID)
	require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "\"status\":\"success\"",
		"the runtime request reached the selfcheck artifact")

	response = selfcheckNodeRequest(t, http.MethodPost, "/api/self_check/missing-task/fix", nil, env.token, node.ID)
	require.Equal(t, http.StatusNotImplemented, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "not auto-fixable")

	conn, httpResponse, err := selfcheckWebSocket(t, env.queryToken, node.ID)
	require.NoError(t, err)
	if httpResponse != nil {
		defer httpResponse.Body.Close()
	}
	defer conn.Close()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)))
	_, message, err := conn.ReadMessage()
	require.NoError(t, err)
	require.JSONEq(t, `{"message":"ok"}`, string(message))
}

// TestSelfCheckModuleIsListedAsAnExternalModule checks that the artifact
// registry reports selfcheck instead of a builtin and that the page is
// attributed to it.
func TestSelfCheckModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupSelfCheckExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "selfcheck", module.Manifest().Name, "selfcheck is still compiled into the core")
	}

	response := selfcheckRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Features         []string          `json:"features"`
				Pages            []string          `json:"pages"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
				CapabilityScopes map[string]string `json:"capability_scopes"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	found := false
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "selfcheck" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "selfcheck is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Contains(t, plugin.Manifest.Permissions, "http")
		require.Contains(t, plugin.Manifest.Permissions, "websocket")
		require.Contains(t, plugin.Manifest.Permissions, "ui")
		require.Equal(t, []string{"selfcheck"}, plugin.Manifest.Features)
		require.Equal(t, []string{"/system/self_check"}, plugin.Manifest.Pages)
		require.Equal(t, []string{"selfcheck"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"settings"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["settings"])
	}
	require.True(t, found, "the selfcheck artifact is not registered")

	page, found := selfcheckNavigation(t, env.token)
	require.True(t, found, "the self-check page is not attributed to the selfcheck artifact")
	require.Equal(t, "selfcheck", page.Module)
	require.True(t, page.Enabled)
	require.NotContains(t, page.MissingCapabilities, "settings")

	// The setup routes stay core-owned even after the artifact is removed.
	UninstallArtifactModule(t, "selfcheck")
	cosyRouter.Init()
	InitRouter()
	setupRoute := false
	for _, route := range cosyRouter.GetEngine().Routes() {
		if route.Method == http.MethodGet && route.Path == "/api/setup/self_check" {
			setupRoute = true
		}
	}
	require.True(t, setupRoute, "the core-owned setup route disappeared with the artifact")
	InstallArtifactModule(t, "selfcheck-controller")
}

// selfcheckNavigation returns the /system/self_check navigation page.
func selfcheckNavigation(t *testing.T, token string) (page *struct {
	Path                string   `json:"path"`
	Module              string   `json:"module"`
	Enabled             bool     `json:"enabled"`
	MissingCapabilities []string `json:"missing_capabilities"`
}, found bool) {
	t.Helper()
	response := selfcheckRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []struct {
			Path                string   `json:"path"`
			Module              string   `json:"module"`
			Enabled             bool     `json:"enabled"`
			MissingCapabilities []string `json:"missing_capabilities"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == "/system/self_check" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// selfcheckInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func selfcheckInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "selfcheck", "1.0.0", artifactModuleName("selfcheck-controller"))
}

// TestSelfCheckModuleLifecycle covers disable, enable, remove, purge and
// reinstall. The artifact serves the migrated prefix and the page; a missing
// artifact is a 404 rather than a fallback to a compiled handler.
func TestSelfCheckModuleLifecycle(t *testing.T) {
	env := setupSelfCheckExternalization(t)
	status := func() int {
		return selfcheckRequest(t, http.MethodGet, "/api/self_check", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, selfcheckInstalledArtifact(t))

	response := selfcheckRequest(t, http.MethodPost, "/api/plugins/selfcheck/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, selfcheckInstalledArtifact(t), "disabling a module must keep its artifact")
	page, found := selfcheckNavigation(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled selfcheck module must hide the page")

	response = selfcheckRequest(t, http.MethodPost, "/api/plugins/selfcheck/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = selfcheckRequest(t, http.MethodDelete, "/api/plugins/selfcheck", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, selfcheckInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = selfcheckNavigation(t, env.token)
	require.False(t, found, "removing the selfcheck module must hide the page")

	InstallArtifactModule(t, "selfcheck-controller")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, selfcheckInstalledArtifact(t))
	page, found = selfcheckNavigation(t, env.token)
	require.True(t, found)
	require.True(t, page.Enabled)

	response = selfcheckRequest(t, http.MethodDelete, "/api/plugins/selfcheck?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, selfcheckInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "selfcheck-controller")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, selfcheckInstalledArtifact(t))
}
