//go:build unembed

package router

import (
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	usersbasestore "github.com/0xJacky/Nginx-UI/internal/modules/usersbase/store"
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

// acmeRouterCryptoSecret encrypts the secrets in the seeded fixture records.
const acmeRouterCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

// acmeTestEnvironment bundles the file-backed controller database, the app.ini
// the artifact reads and the seeded records.
type acmeTestEnvironment struct {
	user          *model.User
	token         string
	confPath      string
	acmeUser      *model.AcmeUser
	dnsCredential *model.DnsCredential
}

// setupAcmeExternalization prepares a file-backed database because the artifact
// opens the controller database from its own process; the shared in-memory test
// database is not visible across processes. app.ini carries the same database
// name and crypto secret, so the artifact resolves them the way the kernel
// does.
func setupAcmeExternalization(t *testing.T) *acmeTestEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalDemo := settings.NodeSettings.Demo
	originalWhitelist := settings.AuthSettings.IPWhiteList
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NodeSettings.Demo = originalDemo
		settings.AuthSettings.IPWhiteList = originalWhitelist
		model.Use(nil)
		// The first host construction starts the builtin storage providers
		// against whatever database is active. This test uses a throwaway file
		// database, so reset those providers and the host; the next test
		// rebuilds both against its own database instead of inheriting these
		// handles. The providers short-circuit a re-registration on the same
		// broker, so a host reset alone is not enough.
		usersbasestore.Disable()
		backupstore.Disable()
		dnsstore.Disable()
		plugins.ResetHostForTest()
	})
	cSettings.AppSettings.JwtSecret = "acme-router-test-secret"
	settings.CryptoSettings.Secret = acmeRouterCryptoSecret
	settings.NodeSettings.Demo = false
	settings.AuthSettings.IPWhiteList = nil

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = acme-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = acme

[crypto]
Secret = `+acmeRouterCryptoSecret+`

[node]
Name = acme-router-test
Demo = false
`), 0o644))

	// The core handler the runtime fallback and the artifact both use reads the
	// generic cosy layer, which needs the core models registered and the
	// process-wide database initialized. The artifact opens the same file.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "acme.db")))
	model.Use(database)
	query.Init(database)

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   "admin",
		Status: true,
	}
	require.NoError(t, database.Create(currentUser).Error)
	acmeUser := &model.AcmeUser{
		Name: "artifact-acme-account", Email: "artifact-acme@example.com",
		CADir:    "https://acme.example/dir",
		EABKeyID: "artifact-eab-key", EABHMACKey: "artifact-eab-hmac",
		Key: model.PrivateKey{X: big.NewInt(11), Y: big.NewInt(22), D: big.NewInt(33)},
	}
	require.NoError(t, database.Create(acmeUser).Error)
	dnsCredential := &model.DnsCredential{
		Name: "artifact-cloudflare", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": "artifact-token"}},
		},
	}
	require.NoError(t, database.Create(dnsCredential).Error)

	cSettings.ConfPath = confPath
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	InstallArtifactModule(t, "acme-controller")
	return &acmeTestEnvironment{
		user: currentUser, token: payload.Token, confPath: confPath,
		acmeUser: acmeUser, dnsCredential: dnsCredential,
	}
}

// acmeRequest re-initializes the router for every call, like the other artifact
// matrices, so a pooled Gin context cannot be reused asynchronously.
func acmeRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return acmeNodeRequest(t, method, path, body, token, 0)
}

func acmeNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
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

// TestAcmeArtifactServesTheManagementAPI proves the migrated account, DNS
// credential and DNS provider routes are answered by the artifact process.
func TestAcmeArtifactServesTheManagementAPI(t *testing.T) {
	env := setupAcmeExternalization(t)

	accounts := acmeRequest(t, http.MethodGet, "/api/acme_users", nil, env.token)
	require.Equal(t, http.StatusOK, accounts.Code, accounts.Body.String())
	var accountList struct {
		Data []struct {
			ID   uint64 `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(accounts.Body.Bytes(), &accountList))
	require.Len(t, accountList.Data, 1)
	require.Equal(t, env.acmeUser.Name, accountList.Data[0].Name)
	require.Equal(t, env.acmeUser.ID, accountList.Data[0].ID)

	account := acmeRequest(t, http.MethodGet,
		"/api/acme_users/"+strconv.FormatUint(env.acmeUser.ID, 10), nil, env.token)
	require.Equal(t, http.StatusOK, account.Code, account.Body.String())
	require.Contains(t, account.Body.String(), env.acmeUser.Email)
	require.Contains(t, account.Body.String(), env.acmeUser.EABKeyID)

	credentials := acmeRequest(t, http.MethodGet, "/api/dns_credentials", nil, env.token)
	require.Equal(t, http.StatusOK, credentials.Code, credentials.Body.String())
	var credentialList struct {
		Data []struct {
			ID   uint64 `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(credentials.Body.Bytes(), &credentialList))
	require.Len(t, credentialList.Data, 1)
	require.Equal(t, env.dnsCredential.Name, credentialList.Data[0].Name)

	credential := acmeRequest(t, http.MethodGet,
		"/api/dns_credentials/"+strconv.FormatUint(env.dnsCredential.ID, 10), nil, env.token)
	require.Equal(t, http.StatusOK, credential.Code, credential.Body.String())
	require.Contains(t, credential.Body.String(), "artifact-token")

	providers := acmeRequest(t, http.MethodGet, "/api/certificate/dns_providers", nil, env.token)
	require.Equal(t, http.StatusOK, providers.Code, providers.Body.String())
	require.Contains(t, providers.Body.String(), "cloudflare")

	provider := acmeRequest(t, http.MethodGet, "/api/certificate/dns_provider/cloudflare", nil, env.token)
	require.Equal(t, http.StatusOK, provider.Code, provider.Body.String())
	require.Contains(t, provider.Body.String(), "cloudflare")
}

// TestAcmeRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated ACME management prefixes.
func TestAcmeRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupAcmeExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/acme_users"},
			{http.MethodGet, "/api/acme_users/1"},
			{http.MethodPost, "/api/acme_users"},
			{http.MethodPost, "/api/acme_users/1/register"},
			{http.MethodPost, "/api/acme_users/1/rotate"},
			{http.MethodDelete, "/api/acme_users/1"},
			{http.MethodGet, "/api/dns_credentials"},
			{http.MethodGet, "/api/dns_credentials/1"},
			{http.MethodPost, "/api/dns_credentials"},
			{http.MethodDelete, "/api/dns_credentials/1"},
			{http.MethodGet, "/api/certificate/dns_providers"},
		} {
			response := acmeRequest(t, target.method, target.path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestAcmeRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core handler, while a local full core dispatches to the
// artifact. The artifact handler never runs for a runtime node and the core
// handler never runs for a full node.
func TestAcmeRouteHandlerSelectsWhoServes(t *testing.T) {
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
			handler := runtimeOrArtifact(
				func(*gin.Context) { runtimeServed = true },
				func(*gin.Context) { artifactServed = true },
			)
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest(http.MethodGet, "/api/acme_users", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// acmeRuntimeNode stores a minimal-agent node. It has no credential, so any
// agent call fails fast instead of reaching the network.
func acmeRuntimeNode(t *testing.T) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:    "acme-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)
	return node
}

// TestAcmeRuntimeNodeKeepsTheCoreHandler proves the runtime fallback survives
// the artifact removal: a runtime node is still served by the core handler
// while a local full core answers 404 once the artifact is gone.
func TestAcmeRuntimeNodeKeepsTheCoreHandler(t *testing.T) {
	env := setupAcmeExternalization(t)
	node := acmeRuntimeNode(t)

	runtimeResponse := acmeNodeRequest(t, http.MethodGet, "/api/acme_users", nil, env.token, node.ID)
	require.Equal(t, http.StatusOK, runtimeResponse.Code, runtimeResponse.Body.String())
	require.Contains(t, runtimeResponse.Body.String(), env.acmeUser.Name)

	UninstallArtifactModule(t, "acme")
	require.Equal(t, http.StatusNotFound,
		acmeRequest(t, http.MethodGet, "/api/acme_users", nil, env.token).Code,
		"a local full core must not fall back once the artifact is removed")

	runtimeResponse = acmeNodeRequest(t, http.MethodGet, "/api/acme_users", nil, env.token, node.ID)
	require.Equal(t, http.StatusOK, runtimeResponse.Code, runtimeResponse.Body.String())
	require.Contains(t, runtimeResponse.Body.String(), env.acmeUser.Name,
		"a runtime node must keep the core handler after the artifact is removed")

	InstallArtifactModule(t, "acme-controller")
}

// acmeRouteHandlerString returns the last handler of one registered route.
func acmeRouteHandlerString(t *testing.T, method, path string) string {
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

// acmeRouteHandlerNames returns every handler in the chain of one route. A
// probe middleware registered before the router captures the chain without
// running the route itself, so the audit needs no authorization or side effect.
func acmeRouteHandlerNames(t *testing.T, method, path, requestPath string) []string {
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

// TestAcmeIssuanceStaysCoreOwned pins the WebSocket route ownership: the
// issuance endpoint is registered explicitly in router/routers.go, carries the
// secure-session and demo gates, and survives an uninstall.
func TestAcmeIssuanceStaysCoreOwned(t *testing.T) {
	env := setupAcmeExternalization(t)
	issuanceHandler := func() string {
		return acmeRouteHandlerString(t, http.MethodGet, "/api/domain/:name/cert")
	}
	issuanceChain := func() []string {
		return acmeRouteHandlerNames(t, http.MethodGet, "/api/domain/:name/cert", "/api/domain/artifact.example.com/cert")
	}
	require.Contains(t, issuanceHandler(), "acme.IssueCert")
	require.Contains(t, issuanceChain(), "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1")
	require.Contains(t, issuanceChain(), "github.com/0xJacky/Nginx-UI/internal/middleware.RejectInDemo.func1")

	// A plain GET reaches the core issuance handler, which answers 400 for a
	// missing WebSocket handshake rather than the module dispatcher's 404.
	response := acmeRequest(t, http.MethodGet, "/api/domain/artifact.example.com/cert", nil, env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())

	UninstallArtifactModule(t, "acme")
	require.Contains(t, issuanceHandler(), "acme.IssueCert")
	response = acmeRequest(t, http.MethodGet, "/api/domain/artifact.example.com/cert", nil, env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())

	InstallArtifactModule(t, "acme-controller")
}

// TestAcmeModuleIsListedAsAnExternalModule checks the manifest, the core route
// gates, the page attribution and that no compiled acme builtin remains.
func TestAcmeModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupAcmeExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "acme", module.Manifest().Name, "acme is still compiled into the core")
	}

	// The core registration keeps the pre-migration step-up and demo gates.
	for _, target := range []struct {
		method      string
		path        string
		requestPath string
	}{
		{http.MethodPost, "/api/acme_users", "/api/acme_users"},
		{http.MethodPost, "/api/acme_users/:id", "/api/acme_users/1"},
		{http.MethodPost, "/api/acme_users/:id/register", "/api/acme_users/1/register"},
		{http.MethodPost, "/api/acme_users/:id/rotate", "/api/acme_users/1/rotate"},
		{http.MethodDelete, "/api/acme_users/:id", "/api/acme_users/1"},
		{http.MethodPatch, "/api/acme_users/:id", "/api/acme_users/1"},
		{http.MethodPost, "/api/dns_credentials", "/api/dns_credentials"},
		{http.MethodPost, "/api/dns_credentials/:id", "/api/dns_credentials/1"},
		{http.MethodDelete, "/api/dns_credentials/:id", "/api/dns_credentials/1"},
	} {
		names := acmeRouteHandlerNames(t, target.method, target.path, target.requestPath)
		require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1",
			"%s %s lost its secure-session gate", target.method, target.path)
		require.Contains(t, names, "github.com/0xJacky/Nginx-UI/router.runtimeOrArtifact.func1",
			"%s %s is not served by the acme wrapper", target.method, target.path)
	}
	for _, path := range []string{"register", "rotate"} {
		names := acmeRouteHandlerNames(t, http.MethodPost,
			"/api/acme_users/:id/"+path, "/api/acme_users/1/"+path)
		require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RejectInDemo.func1",
			"%s lost its demo refusal", path)
	}

	response := acmeRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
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
		if plugin.Manifest.Name != "acme" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "acme is still a builtin")
		require.Equal(t, []string{"http"}, plugin.Manifest.Permissions)
		require.Equal(t, []string{"acme"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"dns", "settings"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["dns"])
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["settings"])
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.Contains(t, prefixes, "/api/acme_users")
		require.Contains(t, prefixes, "/api/dns_credentials")
		require.Contains(t, prefixes, "/api/certificate/dns_providers")
	}
	require.True(t, found, "the acme artifact is not registered")

	// No page is attributed to acme: the certificate page belongs to
	// cert-store and issuance has no page of its own.
	navigation := acmeRequest(t, http.MethodGet, "/api/modules/navigation", nil, env.token)
	require.Equal(t, http.StatusOK, navigation.Code, navigation.Body.String())
	var pages struct {
		Pages []struct {
			Path   string `json:"path"`
			Module string `json:"module"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(navigation.Body.Bytes(), &pages))
	for _, page := range pages.Pages {
		require.NotEqual(t, "acme", page.Module, "the acme artifact must not own %s", page.Path)
	}
}

// acmeInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func acmeInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "acme", "1.0.0", artifactModuleName("acme-controller"))
}

// TestAcmeModuleLifecycle covers disable, enable, remove, purge and reinstall.
// The artifact serves the migrated prefix; a missing artifact is a 404 rather
// than a fallback to a compiled handler.
func TestAcmeModuleLifecycle(t *testing.T) {
	env := setupAcmeExternalization(t)
	status := func() int {
		return acmeRequest(t, http.MethodGet, "/api/acme_users", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, acmeInstalledArtifact(t))

	response := acmeRequest(t, http.MethodPost, "/api/plugins/acme/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, acmeInstalledArtifact(t), "disabling a module must keep its artifact")

	response = acmeRequest(t, http.MethodPost, "/api/plugins/acme/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = acmeRequest(t, http.MethodDelete, "/api/plugins/acme", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, acmeInstalledArtifact(t), "uninstalling a module must remove its artifact")

	InstallArtifactModule(t, "acme-controller")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, acmeInstalledArtifact(t))

	response = acmeRequest(t, http.MethodDelete, "/api/plugins/acme?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, acmeInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "acme-controller")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, acmeInstalledArtifact(t))
}
