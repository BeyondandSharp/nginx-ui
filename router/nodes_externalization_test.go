//go:build unembed

package router

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	usersbasestore "github.com/0xJacky/Nginx-UI/internal/modules/usersbase/store"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

// nodesRouterCryptoSecret encrypts the credential in the seeded node record.
const nodesRouterCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

const (
	nodesRouterInstanceID = "6f1c8a44-6a0c-4d8b-9d97-2b0a1f6f6f11"
	nodesRouterNodeSecret = "nodes-router-shared-secret"
	nodesRouterLegacyKey  = "nodes-router-legacy-secret"
)

// nodesTestEnvironment bundles the file-backed controller database, the app.ini
// the artifact reads and the seeded records.
type nodesTestEnvironment struct {
	user            *model.User
	otpUser         *model.User
	token           string
	otpToken        string
	confPath        string
	node            *model.Node
	runtime         *model.Node
	localNamespace  *model.Namespace
	remoteNamespace *model.Namespace
}

// setupNodesExternalization prepares a file-backed database because the
// artifact opens the controller database from its own process; the shared
// in-memory test database is not visible across processes. app.ini carries the
// same database name, crypto secret, node secret and instance id, so the
// artifact resolves them the way the kernel does.
func setupNodesExternalization(t *testing.T) *nodesTestEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	originalNodeSecret := settings.NodeSettings.Secret
	originalDemo := settings.NodeSettings.Demo
	originalWhitelist := settings.AuthSettings.IPWhiteList
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.NodeSettings.Secret = originalNodeSecret
		settings.NodeSettings.Demo = originalDemo
		settings.AuthSettings.IPWhiteList = originalWhitelist
		model.Use(nil)
		// The first host construction starts the builtin storage providers
		// against whatever database is active. This test uses a throwaway file
		// database, so reset those providers and the host; the next test
		// rebuilds both against its own database instead of inheriting these
		// handles.
		usersbasestore.Disable()
		backupstore.Disable()
		dnsstore.Disable()
		analytic.ReplaceNodeMap(nil)
		plugins.ResetHostForTest()
	})
	cSettings.AppSettings.JwtSecret = "nodes-router-test-secret"
	settings.CryptoSettings.Secret = nodesRouterCryptoSecret
	settings.NodeSettings.InstanceID = nodesRouterInstanceID
	settings.NodeSettings.Secret = nodesRouterNodeSecret
	settings.NodeSettings.Demo = false
	settings.AuthSettings.IPWhiteList = nil

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = nodes-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = nodesrouter

[crypto]
Secret = `+nodesRouterCryptoSecret+`

[node]
Name       = nodes-router-test
Secret     = `+nodesRouterNodeSecret+`
InstanceID = `+nodesRouterInstanceID+`
Demo       = false
`), 0o644))

	// The core handler a selected remote node executes reads the generic cosy
	// layer, which needs the core models registered and the process-wide
	// database initialized. The artifact opens the same file.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "nodesrouter.db")))
	model.Use(database)
	query.Init(database)

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   "admin",
		Status: true,
	}
	require.NoError(t, database.Create(currentUser).Error)
	otpUser := &model.User{
		Model:     model.Model{ID: 2},
		Name:      "otp-nodes",
		Status:    true,
		Language:  "en",
		OTPSecret: []byte("otp-enabled"),
	}
	require.NoError(t, database.Create(otpUser).Error)

	node := &model.Node{
		Name: "router-full", URL: "http://127.0.0.1:1", Kind: model.NodeKindFull,
		Enabled: true, AuthMethod: model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte(nodesRouterLegacyKey))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	node.EncryptedLegacySecret = encrypted

	runtime := &model.Node{
		Name: "router-runtime", URL: "http://127.0.0.1:1", Kind: model.NodeKindRuntime,
		Enabled: true, AuthMethod: model.NodeAuthMethodPaired,
		CredentialStatus: model.NodeCredentialStatusUnpaired,
	}
	require.NoError(t, database.Create(runtime).Error)

	localNamespace := &model.Namespace{
		Name: "router-local", DeployMode: model.DeployModeLocal,
		PostSyncAction: model.PostSyncActionNone, UpstreamTestType: model.UpstreamTestLocal,
		SyncStrategy: model.SyncStrategyManual,
	}
	require.NoError(t, database.Create(localNamespace).Error)
	remoteNamespace := &model.Namespace{
		Name: "router-remote", DeployMode: model.DeployModeRemote,
		SyncNodeIds: []uint64{runtime.ID}, PostSyncAction: model.PostSyncActionNone,
		UpstreamTestType: model.UpstreamTestLocal, SyncStrategy: model.SyncStrategyManual,
	}
	require.NoError(t, database.Create(remoteNamespace).Error)

	cSettings.ConfPath = confPath
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	otpPayload, err := internaluser.GenerateJWT(otpUser)
	require.NoError(t, err)
	InstallArtifactModule(t, "nodes")
	return &nodesTestEnvironment{
		user: currentUser, otpUser: otpUser,
		token: payload.Token, otpToken: otpPayload.Token,
		confPath: confPath, node: node, runtime: runtime,
		localNamespace: localNamespace, remoteNamespace: remoteNamespace,
	}
}

// nodesRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be reused asynchronously.
func nodesRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return nodesRequestWithHeaders(t, method, path, body, token, 0, nil)
}

// nodesNodeRequest sends the request with a selected node, which is how the UI
// targets a remote node.
func nodesNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
	t.Helper()
	return nodesRequestWithHeaders(t, method, path, body, token, nodeID, nil)
}

func nodesRequestWithHeaders(t *testing.T, method, path string, body []byte, token string,
	nodeID uint64, headers map[string]string,
) *httptest.ResponseRecorder {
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
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

// nodesRouteHandlerString returns the Gin handler name registered for a route.
func nodesRouteHandlerString(t *testing.T, method, path string) string {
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

// nodesRouteHandlerNames returns the middleware and handler names of one route.
// The request path satisfies the route parameters so the chain is recorded.
func nodesRouteHandlerNames(t *testing.T, method, path, requestPath string) []string {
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

// nodesInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func nodesInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "nodes", "1.0.0", artifactModuleName("nodes"))
}

type nodesNavigationPageState struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}

func nodesNavigationPage(t *testing.T, token, pagePath string) (*nodesNavigationPageState, bool) {
	t.Helper()
	response := nodesRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []nodesNavigationPageState `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == pagePath {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestNodesArtifactServesTheMovedAPI proves the migrated node and namespace
// routes are answered by the artifact process from the shared controller
// database.
func TestNodesArtifactServesTheMovedAPI(t *testing.T) {
	env := setupNodesExternalization(t)
	// The analytic poller belongs to the core, so the test seeds the live node
	// map the dispatcher forwards with the action.
	analytic.ReplaceNodeMap(analytic.TNodeMap{
		env.node.ID: {Node: env.node, NodeStat: analytic.NodeStat{Status: true}},
	})

	list := nodesRequest(t, http.MethodGet, "/api/nodes", nil, env.token)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var nodeList struct {
		Data []struct {
			ID     uint64 `json:"id"`
			Name   string `json:"name"`
			Status bool   `json:"status"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &nodeList))
	require.Len(t, nodeList.Data, 2)
	var foundLive bool
	for _, node := range nodeList.Data {
		if node.ID == env.node.ID {
			foundLive = true
			require.Equal(t, env.node.Name, node.Name)
			require.True(t, node.Status, "the core node status snapshot was not restored by the artifact")
		}
	}
	require.True(t, foundLive)

	nodeID := strconv.FormatUint(env.node.ID, 10)
	detail := nodesRequest(t, http.MethodGet, "/api/nodes/"+nodeID, nil, env.token)
	require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
	require.Contains(t, detail.Body.String(), env.node.Name)

	inventory := nodesRequest(t, http.MethodGet, "/api/node_inventory_summary", nil, env.token)
	require.Equal(t, http.StatusOK, inventory.Code, inventory.Body.String())

	create := nodesRequest(t, http.MethodPost, "/api/nodes",
		[]byte(`{"name":"router-created","url":"http://127.0.0.1:9002","enabled":false}`), env.token)
	require.Equal(t, http.StatusCreated, create.Code, create.Body.String())
	var created model.Node
	require.NoError(t, json.Unmarshal(create.Body.Bytes(), &created))
	require.NotZero(t, created.ID)
	var stored model.Node
	require.NoError(t, model.UseDB().Where("id = ?", created.ID).First(&stored).Error)

	edit := nodesRequest(t, http.MethodPost, "/api/nodes/"+strconv.FormatUint(created.ID, 10),
		[]byte(`{"name":"router-edited","url":"http://127.0.0.1:9002","enabled":false}`), env.token)
	require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())
	require.NoError(t, model.UseDB().Where("id = ?", created.ID).First(&stored).Error)
	require.Equal(t, "router-edited", stored.Name)

	deleted := nodesRequest(t, http.MethodDelete, "/api/nodes/"+strconv.FormatUint(created.ID, 10), nil, env.token)
	require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	var count int64
	require.NoError(t, model.UseDB().Model(&model.Node{}).Where("id = ?", created.ID).Count(&count).Error)
	require.Zero(t, count)

	recovered := nodesRequest(t, http.MethodPatch, "/api/nodes/"+strconv.FormatUint(created.ID, 10), nil, env.token)
	require.Equal(t, http.StatusNoContent, recovered.Code, recovered.Body.String())
	require.NoError(t, model.UseDB().Model(&model.Node{}).Where("id = ?", created.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)

	// The secret reveal keeps its own verified-two-factor gate: the core marker
	// is forwarded as action data, and a plain administrator is refused.
	unverified := nodesRequest(t, http.MethodGet, "/api/nodes/"+nodeID+"/secret", nil, env.token)
	require.Equal(t, http.StatusUnauthorized, unverified.Code, unverified.Body.String())
	require.Contains(t, unverified.Body.String(), "Two-factor authentication is required")
	sessionID := internaluser.SetSecureSessionID(env.otpUser.ID)
	revealed := nodesRequestWithHeaders(t, http.MethodGet, "/api/nodes/"+nodeID+"/secret", nil,
		env.otpToken, 0, map[string]string{"X-Secure-Session-ID": sessionID})
	require.Equal(t, http.StatusOK, revealed.Code, revealed.Body.String())
	require.Contains(t, revealed.Body.String(), nodesRouterLegacyKey)

	// The namespace list keeps both views. The local view excludes a
	// remote-deploy namespace; the runtime view keeps only the namespaces
	// deployed to the selected node, which the core forwards as action data.
	localView := nodesRequest(t, http.MethodGet, "/api/namespaces", nil, env.token)
	require.Equal(t, http.StatusOK, localView.Code, localView.Body.String())
	require.Contains(t, localView.Body.String(), env.localNamespace.Name)
	require.NotContains(t, localView.Body.String(), env.remoteNamespace.Name)

	runtimeView := nodesNodeRequest(t, http.MethodGet, "/api/namespaces", nil, env.token, env.runtime.ID)
	require.Equal(t, http.StatusOK, runtimeView.Code, runtimeView.Body.String())
	require.Contains(t, runtimeView.Body.String(), env.remoteNamespace.Name)
	require.NotContains(t, runtimeView.Body.String(), env.localNamespace.Name)

	namespaceBody := `{"name":"router-created-ns","sync_node_ids":[],"post_sync_action":"none",` +
		`"upstream_test_type":"local","deploy_mode":"local","sync_strategy":"manual","sync_interval_minutes":30}`
	namespaceCreated := nodesRequest(t, http.MethodPost, "/api/namespaces", []byte(namespaceBody), env.token)
	require.Equal(t, http.StatusOK, namespaceCreated.Code, namespaceCreated.Body.String())
	var namespace model.Namespace
	require.NoError(t, json.Unmarshal(namespaceCreated.Body.Bytes(), &namespace))
	require.NotZero(t, namespace.ID)
	namespaceUpdated := nodesRequest(t, http.MethodPost,
		"/api/namespaces/"+strconv.FormatUint(namespace.ID, 10),
		[]byte(strings.Replace(namespaceBody, "router-created-ns", "router-renamed-ns", 1)), env.token)
	require.Equal(t, http.StatusOK, namespaceUpdated.Code, namespaceUpdated.Body.String())
	var storedNamespace model.Namespace
	require.NoError(t, model.UseDB().Where("id = ?", namespace.ID).First(&storedNamespace).Error)
	require.Equal(t, "router-renamed-ns", storedNamespace.Name)
	namespaceDeleted := nodesRequest(t, http.MethodDelete,
		"/api/namespaces/"+strconv.FormatUint(namespace.ID, 10), nil, env.token)
	require.Equal(t, http.StatusNoContent, namespaceDeleted.Code, namespaceDeleted.Body.String())
	namespaceRecovered := nodesRequest(t, http.MethodPost,
		"/api/namespaces/"+strconv.FormatUint(namespace.ID, 10)+"/recover", nil, env.token)
	require.Contains(t, []int{http.StatusOK, http.StatusNoContent}, namespaceRecovered.Code,
		namespaceRecovered.Body.String())

	// The cluster control mutations moved too. An empty node list is a no-op
	// the handler accepts without reaching a node.
	reload := nodesRequest(t, http.MethodPost, "/api/nodes/reload_nginx",
		[]byte(`{"node_ids":[]}`), env.token)
	require.Equal(t, http.StatusOK, reload.Code, reload.Body.String())

	// The reboot control only accepts a runtime node; the point here is that
	// the moved route still carries its administrator gates after the
	// migration.
	reboot := nodesRequest(t, http.MethodPost, "/api/nodes/"+nodeID+"/reboot", nil, env.token)
	require.Equal(t, http.StatusBadRequest, reboot.Code, reboot.Body.String())
	require.Contains(t, reboot.Body.String(), "runtime agent")

	// The legacy pairing upgrade is authenticated by the shared node secret in
	// the core and reads the node principal the dispatcher forwarded.
	publicKey := make([]byte, 32)
	for index := range publicKey {
		publicKey[index] = byte(index + 1)
	}
	pairBody, err := json.Marshal(map[string]string{
		"controller_instance_id": uuid.NewString(),
		"public_key":             base64.RawURLEncoding.EncodeToString(publicKey),
	})
	require.NoError(t, err)
	paired := nodesRequestWithHeaders(t, http.MethodPost, "/api/node/pair/upgrade", pairBody, "", 0,
		map[string]string{"X-Node-Secret": nodesRouterNodeSecret})
	require.Equal(t, http.StatusCreated, paired.Code, paired.Body.String())
	var pairing struct {
		CredentialID     string `json:"credential_id"`
		TargetInstanceID string `json:"target_instance_id"`
		Confirmation     string `json:"confirmation"`
	}
	require.NoError(t, json.Unmarshal(paired.Body.Bytes(), &pairing))
	require.NotEmpty(t, pairing.CredentialID)
	require.Equal(t, nodesRouterInstanceID, pairing.TargetInstanceID)
	require.NotEmpty(t, pairing.Confirmation)
	var credential model.NodeControllerCredential
	require.NoError(t, model.UseDB().Where("credential_id = ?", pairing.CredentialID).First(&credential).Error)

	// A browser signed in with a JWT is not a node, so the pairing handler
	// refuses it instead of relying on the artifact having no principal.
	browserPairing := nodesRequest(t, http.MethodPost, "/api/node/pair/upgrade", pairBody, env.token)
	require.Equal(t, http.StatusForbidden, browserPairing.Code, browserPairing.Body.String())
}

// TestNodesRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated nodes prefixes.
func TestNodesRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupNodesExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/nodes"},
			{http.MethodGet, "/api/nodes/1"},
			{http.MethodGet, "/api/node_inventory_summary"},
			{http.MethodGet, "/api/namespaces"},
			{http.MethodPost, "/api/nodes"},
			{http.MethodDelete, "/api/nodes/1"},
			{http.MethodPost, "/api/node/pair/upgrade"},
		} {
			response := nodesRequest(t, target.method, target.path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestNodesGatesStayAheadOfTheArtifact keeps the step-up and interactive gates
// on the moved routes: an OTP user without a secure session is refused before
// the dispatch, a node principal is not an interactive administrator, and both
// still hold after the artifact is uninstalled.
func TestNodesGatesStayAheadOfTheArtifact(t *testing.T) {
	env := setupNodesExternalization(t)
	requireGate := func() {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/api/nodes"},
			{http.MethodPost, "/api/nodes/1"},
			{http.MethodPost, "/api/nodes/1/credentials/rotate"},
			{http.MethodDelete, "/api/nodes/1"},
			{http.MethodGet, "/api/nodes/1/secret"},
			{http.MethodPost, "/api/nodes/reload_nginx"},
			{http.MethodPost, "/api/namespaces"},
			{http.MethodDelete, "/api/namespaces/1"},
		} {
			response := nodesRequest(t, target.method, target.path, nil, env.otpToken)
			require.Equal(t, http.StatusUnauthorized, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.Contains(t, response.Body.String(), "Secure Session ID is empty")
		}
		// A node principal is authenticated by the core, but the
		// administrator surface still refuses it.
		nodeAuthenticated := nodesRequestWithHeaders(t, http.MethodPost, "/api/nodes", nil, "", 0,
			map[string]string{"X-Node-Secret": nodesRouterNodeSecret})
		require.Equal(t, http.StatusForbidden, nodeAuthenticated.Code, nodeAuthenticated.Body.String())
		require.Contains(t, nodeAuthenticated.Body.String(), "interactive administrator")
	}
	requireGate()

	UninstallArtifactModule(t, "nodes")
	requireGate()
	InstallArtifactModule(t, "nodes")
}

// TestNodesRuntimeNodeIsControllerLocal proves node management is answered by
// the controller artifact even when a runtime node is selected, and that a path
// the pre-migration Proxy refused stays refused.
func TestNodesRuntimeNodeIsControllerLocal(t *testing.T) {
	env := setupNodesExternalization(t)

	response := nodesNodeRequest(t, http.MethodGet, "/api/nodes", nil, env.token, env.runtime.ID)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), env.node.Name)

	// POST /api/namespace/sync is not a runtime route prefix, so the Proxy
	// middleware keeps its pre-migration 409.
	refused := nodesNodeRequest(t, http.MethodPost, "/api/namespace/sync",
		[]byte(`{"name":"router-local"}`), env.token, env.runtime.ID)
	require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
	require.Contains(t, refused.Body.String(), "not available on a runtime node")

	// The artifact is a real uninstall: the controller-local route answers 404
	// and there is no compiled-in fallback.
	UninstallArtifactModule(t, "nodes")
	local := nodesRequest(t, http.MethodGet, "/api/nodes", nil, env.token)
	require.Equal(t, http.StatusNotFound, local.Code, local.Body.String())
	runtimeSelected := nodesNodeRequest(t, http.MethodGet, "/api/nodes", nil, env.token, env.runtime.ID)
	require.Equal(t, http.StatusNotFound, runtimeSelected.Code, runtimeSelected.Body.String())
	InstallArtifactModule(t, "nodes")
}

// TestNodesEnabledWebSocketStaysCoreOwned pins the ownership boundary: the
// enabled-node WebSocket is registered by router/routers.go with its original
// middleware, it never dispatches to the artifact, and it survives an artifact
// uninstall.
func TestNodesEnabledWebSocketStaysCoreOwned(t *testing.T) {
	env := setupNodesExternalization(t)
	assertCoreOwned := func() {
		handler := nodesRouteHandlerString(t, http.MethodGet, "/api/nodes/enabled")
		require.Contains(t, handler, "GetAllEnabledNodeWS", "the enabled-node WebSocket must stay core-owned")
		require.NotContains(t, handler, "DispatchLegacyWS")
		require.NotContains(t, handler, "nodesRouteHandler")

		names := nodesRouteHandlerNames(t, http.MethodGet, "/api/nodes/enabled", "/api/nodes/enabled")
		joined := strings.Join(names, ",")
		require.Contains(t, joined, "GetAllEnabledNodeWS")
		require.Contains(t, joined, "middleware.AuthRequiredWS", "the WebSocket lost its original middleware")
		require.Contains(t, joined, "middleware.ProxyWs", "the WebSocket lost its original middleware")
		require.NotContains(t, joined, "DispatchLegacyWS")
	}
	assertCoreOwned()

	// The manifest claims the HTTP prefixes only, so the WebSocket is never
	// routed to the artifact.
	manifest := nodesRequest(t, http.MethodGet, "/api/plugins/nodes", nil, env.token)
	require.Equal(t, http.StatusOK, manifest.Code, manifest.Body.String())
	{
		var plugin struct {
			Manifest struct {
				LegacyRoutes []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
			} `json:"manifest"`
		}
		require.NoError(t, json.Unmarshal(manifest.Body.Bytes(), &plugin))
		for _, route := range plugin.Manifest.LegacyRoutes {
			require.NotEqual(t, "/api/nodes/enabled", route.Prefix)
		}
	}

	UninstallArtifactModule(t, "nodes")
	assertCoreOwned()
	InstallArtifactModule(t, "nodes")
}

// TestNodesModuleIsListedAsAnExternalModule checks the manifest, the page
// attribution and that no compiled nodes builtin remains.
func TestNodesModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupNodesExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "nodes", module.Manifest().Name, "nodes is still compiled into the core")
	}

	response := nodesRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
				Pages            []string          `json:"pages"`
				CapabilityScopes map[string]string `json:"capability_scopes"`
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
		if plugin.Manifest.Name != "nodes" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "nodes is still a builtin")
		require.ElementsMatch(t, []string{"http", "websocket", "secrets"}, plugin.Manifest.Permissions)
		require.Equal(t, []string{"nodes"}, plugin.Manifest.Provides)
		require.ElementsMatch(t, []string{"files", "certificates"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["files"])
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["certificates"])
		require.Equal(t, []string{"/nodes", "/namespaces"}, plugin.Manifest.Pages)
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.ElementsMatch(t, []string{
			"/api/nodes", "/api/node/pair", "/api/node/credentials",
			"/api/node_inventory_summary", "/api/namespaces", "/api/namespace",
		}, prefixes, "the artifact must claim the HTTP surface only")
	}
	require.True(t, found, "the nodes artifact is not registered")

	for _, pagePath := range []string{"/nodes", "/namespaces"} {
		page, found := nodesNavigationPage(t, env.token, pagePath)
		require.True(t, found, "the %s page is not attributed to the nodes artifact", pagePath)
		require.Equal(t, "nodes", page.Module)
		require.True(t, page.Enabled)
	}
}

// TestNodesArtifactRoutesKeepTheBuiltinGates audits the explicit core
// registration: every moved route stays behind the controller-local wrapper,
// reads keep only the group authentication, the administrator surface keeps the
// interactive-user and secure-session gates, and the mutations keep the
// secure-session step-up gate the builtin mount applied.
func TestNodesArtifactRoutesKeepTheBuiltinGates(t *testing.T) {
	setupNodesExternalization(t)

	reads := []struct {
		method      string
		path        string
		requestPath string
	}{
		{http.MethodPost, "/api/node/pair/upgrade", "/api/node/pair/upgrade"},
		{http.MethodGet, "/api/nodes", "/api/nodes"},
		{http.MethodGet, "/api/node_inventory_summary", "/api/node_inventory_summary"},
		{http.MethodGet, "/api/nodes/:id", "/api/nodes/1"},
		{http.MethodGet, "/api/namespaces", "/api/namespaces"},
		{http.MethodGet, "/api/namespaces/:id", "/api/namespaces/1"},
		{http.MethodPost, "/api/node/credentials/:credential_id/rotation", "/api/node/credentials/cred/rotation"},
		{http.MethodPost, "/api/node/credentials/:credential_id/rotation/confirm", "/api/node/credentials/cred/rotation/confirm"},
	}
	for _, target := range reads {
		names := nodesRouteHandlerNames(t, target.method, target.path, target.requestPath)
		joined := strings.Join(names, ",")
		require.Contains(t, joined, "nodesRouteHandler",
			"%s %s is not selected by the controller-local wrapper", target.method, target.path)
		require.NotContains(t, joined, "middleware.RequireSecureSession",
			"%s %s is not a mutation and must keep only the group authentication", target.method, target.path)
		require.NotContains(t, joined, "middleware.RequireInteractiveUser",
			"%s %s is not an administrator route", target.method, target.path)
	}

	admin := []struct {
		method      string
		path        string
		requestPath string
	}{
		{http.MethodPost, "/api/nodes", "/api/nodes"},
		{http.MethodPost, "/api/nodes/:id", "/api/nodes/1"},
		{http.MethodPatch, "/api/nodes/:id", "/api/nodes/1"},
		{http.MethodDelete, "/api/nodes/:id", "/api/nodes/1"},
		{http.MethodPost, "/api/nodes/load_from_settings", "/api/nodes/load_from_settings"},
		{http.MethodGet, "/api/nodes/:id/secret", "/api/nodes/1/secret"},
		{http.MethodGet, "/api/nodes/:id/credentials", "/api/nodes/1/credentials"},
		{http.MethodPost, "/api/nodes/:id/credentials/rotate", "/api/nodes/1/credentials/rotate"},
		{http.MethodPost, "/api/nodes/:id/auth-upgrade/retry", "/api/nodes/1/auth-upgrade/retry"},
		{http.MethodGet, "/api/node/credentials", "/api/node/credentials"},
		{http.MethodDelete, "/api/node/credentials/:credential_id", "/api/node/credentials/cred"},
	}
	for _, target := range admin {
		names := nodesRouteHandlerNames(t, target.method, target.path, target.requestPath)
		joined := strings.Join(names, ",")
		require.Contains(t, joined, "nodesRouteHandler",
			"%s %s is not selected by the controller-local wrapper", target.method, target.path)
		require.Contains(t, joined, "middleware.RequireInteractiveUser",
			"%s %s lost its interactive-user gate", target.method, target.path)
		require.Contains(t, joined, "middleware.RequireSecureSession",
			"%s %s lost its secure-session gate", target.method, target.path)
	}

	mutations := []struct {
		method      string
		path        string
		requestPath string
	}{
		{http.MethodPost, "/api/nodes/reload_nginx", "/api/nodes/reload_nginx"},
		{http.MethodPost, "/api/nodes/restart_nginx", "/api/nodes/restart_nginx"},
		{http.MethodPost, "/api/nodes/sync", "/api/nodes/sync"},
		{http.MethodPost, "/api/namespace/sync", "/api/namespace/sync"},
		{http.MethodPost, "/api/namespaces/:id/sync", "/api/namespaces/1/sync"},
		{http.MethodPost, "/api/namespaces", "/api/namespaces"},
		{http.MethodPost, "/api/namespaces/:id", "/api/namespaces/1"},
		{http.MethodDelete, "/api/namespaces/:id", "/api/namespaces/1"},
		{http.MethodPost, "/api/namespaces/:id/recover", "/api/namespaces/1/recover"},
		{http.MethodPost, "/api/namespaces/order", "/api/namespaces/order"},
	}
	for _, target := range mutations {
		names := nodesRouteHandlerNames(t, target.method, target.path, target.requestPath)
		joined := strings.Join(names, ",")
		require.Contains(t, joined, "nodesRouteHandler",
			"%s %s is not selected by the controller-local wrapper", target.method, target.path)
		require.Contains(t, joined, "middleware.RequireSecureSession",
			"%s %s lost its secure-session gate", target.method, target.path)
		require.NotContains(t, joined, "middleware.RequireInteractiveUser",
			"%s %s is not an administrator route", target.method, target.path)
	}

	reboot := nodesRouteHandlerNames(t, http.MethodPost, "/api/nodes/:id/reboot", "/api/nodes/1/reboot")
	rebootNames := strings.Join(reboot, ",")
	require.Contains(t, rebootNames, "nodesRouteHandler")
	require.Contains(t, rebootNames, "middleware.RequireInteractiveUser")
	require.Contains(t, rebootNames, "middleware.RequireSecureSession")
}

// TestNodesArtifactAppliesAuditRedaction pins the envelope seam: the node
// secret reveal runs in the artifact process but the marker it sets reaches the
// core request context the audit middleware reads.
func TestNodesArtifactAppliesAuditRedaction(t *testing.T) {
	t.Setenv("NGINX_UI_TEST_DISABLE_AUDIT", "1")
	env := setupNodesExternalization(t)
	cosyRouter.Init()
	engine := cosyRouter.GetEngine()
	var sensitiveRequest, sensitiveResponse bool
	engine.Use(func(c *gin.Context) {
		c.Next()
		sensitiveRequest = audit.IsSensitiveRequest(c)
		sensitiveResponse = audit.IsSensitiveResponse(c)
	})
	InitRouter()

	sessionID := internaluser.SetSecureSessionID(env.otpUser.ID)
	request := httptest.NewRequest(http.MethodGet,
		"/api/nodes/"+strconv.FormatUint(env.node.ID, 10)+"/secret", nil)
	request.Header.Set("Authorization", "Bearer "+env.otpToken)
	request.Header.Set("X-Secure-Session-ID", sessionID)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), nodesRouterLegacyKey)
	require.True(t, sensitiveResponse, "the node secret response was not marked sensitive across the artifact boundary")
	// The add handler marks the request body sensitive.
	sensitiveRequest, sensitiveResponse = false, false
	request = httptest.NewRequest(http.MethodPost, "/api/nodes",
		strings.NewReader(`{"name":"audit-node","url":"http://127.0.0.1:9004","enabled":false}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+env.token)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())
	require.True(t, sensitiveRequest, "the node mutation request was not marked sensitive across the artifact boundary")
}

// TestNodesModuleLifecycle covers disable, enable, remove, purge and reinstall.
// The artifact serves the moved API; a missing artifact is a 404 rather than a
// fallback to a compiled handler.
func TestNodesModuleLifecycle(t *testing.T) {
	env := setupNodesExternalization(t)
	status := func() int {
		return nodesRequest(t, http.MethodGet, "/api/nodes", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, nodesInstalledArtifact(t))

	response := nodesRequest(t, http.MethodPost, "/api/plugins/nodes/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, nodesInstalledArtifact(t), "disabling a module must keep its artifact")
	page, found := nodesNavigationPage(t, env.token, "/nodes")
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled nodes module must hide the page")

	response = nodesRequest(t, http.MethodPost, "/api/plugins/nodes/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = nodesRequest(t, http.MethodDelete, "/api/plugins/nodes", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, nodesInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = nodesNavigationPage(t, env.token, "/nodes")
	require.False(t, found, "removing the nodes module must hide the page")

	InstallArtifactModule(t, "nodes")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, nodesInstalledArtifact(t))
	page, found = nodesNavigationPage(t, env.token, "/nodes")
	require.True(t, found)
	require.True(t, page.Enabled)

	response = nodesRequest(t, http.MethodDelete, "/api/plugins/nodes?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, nodesInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "nodes")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, nodesInstalledArtifact(t))
}
