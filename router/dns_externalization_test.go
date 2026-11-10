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

// dnsRouterCryptoSecret encrypts the credential in the seeded fixture records.
const dnsRouterCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

// dnsTestEnvironment bundles the file-backed controller database, the app.ini
// the artifact reads and the seeded records.
type dnsTestEnvironment struct {
	user       *model.User
	otpUser    *model.User
	token      string
	otpToken   string
	confPath   string
	credential *model.DnsCredential
	domain     *model.DnsDomain
	empty      *model.DnsDomain
}

// setupDNSExternalization prepares a file-backed database because the artifact
// opens the controller database from its own process; the shared in-memory test
// database is not visible across processes. app.ini carries the same database
// name and crypto secret, so the artifact resolves them the way the kernel
// does.
func setupDNSExternalization(t *testing.T) *dnsTestEnvironment {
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
	cSettings.AppSettings.JwtSecret = "dns-router-test-secret"
	settings.CryptoSettings.Secret = dnsRouterCryptoSecret
	settings.NodeSettings.Demo = false
	settings.AuthSettings.IPWhiteList = nil

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = dns-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = dnsrouter

[crypto]
Secret = `+dnsRouterCryptoSecret+`

[node]
Name = dns-router-test
Demo = false
`), 0o644))

	// The core handler the runtime fallback calls reads the generic cosy layer,
	// which needs the core models registered and the process-wide database
	// initialized. The artifact opens the same file. The kernel boots the DNS
	// domain storage provider after the database is ready; this fixture mirrors
	// that step so the runtime fallback and the DDNS surface keep reading the
	// table.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "dnsrouter.db")))
	model.Use(database)
	query.Init(database)
	require.NoError(t, dnsstore.Bootstrap())

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   "admin",
		Status: true,
	}
	require.NoError(t, database.Create(currentUser).Error)
	otpUser := &model.User{
		Model:     model.Model{ID: 2},
		Name:      "otp-dns",
		Status:    true,
		Language:  "en",
		OTPSecret: []byte("otp-enabled"),
	}
	require.NoError(t, database.Create(otpUser).Error)

	credential := &model.DnsCredential{
		Name: "router-dns", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": "router-secret"}},
		},
	}
	require.NoError(t, database.Create(credential).Error)
	emptyCredential := &model.DnsCredential{
		Name: "router-dns-empty", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{}},
		},
	}
	require.NoError(t, database.Create(emptyCredential).Error)

	domain := &model.DnsDomain{
		Domain: "router.example.com", Description: "router", DnsCredentialID: credential.ID, Version: 1,
		DDNSConfig: &model.DDNSConfig{
			Enabled: true, IntervalSeconds: 300, IPVersion: "ipv4_ipv6",
			CleanupConflictingRecords: true,
			Targets:                   []model.DDNSRecordTarget{{ID: "rec-1", Name: "www", Type: "A"}},
		},
	}
	require.NoError(t, database.Create(domain).Error)
	empty := &model.DnsDomain{
		Domain: "router-empty.example.com", DnsCredentialID: emptyCredential.ID, Version: 1,
	}
	require.NoError(t, database.Create(empty).Error)

	cSettings.ConfPath = confPath
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	otpPayload, err := internaluser.GenerateJWT(otpUser)
	require.NoError(t, err)
	InstallArtifactModule(t, "dns-controller")
	return &dnsTestEnvironment{
		user: currentUser, otpUser: otpUser, token: payload.Token, otpToken: otpPayload.Token,
		confPath: confPath, credential: credential, domain: domain, empty: empty,
	}
}

// dnsRequest re-initializes the router for every call, like the other artifact
// matrices, so a pooled Gin context cannot be reused asynchronously.
func dnsRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return dnsNodeRequest(t, method, path, body, token, 0)
}

func dnsNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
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

// dnsRouteHandlerString returns the Gin handler name registered for a route.
func dnsRouteHandlerString(t *testing.T, method, path string) string {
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

// dnsRouteHandlerNames returns the middleware and handler names of one route.
// The request path satisfies the route parameters so the chain is recorded.
func dnsRouteHandlerNames(t *testing.T, method, path, requestPath string) []string {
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

// dnsInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func dnsInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "dns", "1.0.0", artifactModuleName("dns-controller"))
}

type dnsNavigationPageState struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}

func dnsNavigationPage(t *testing.T, token string) (*dnsNavigationPageState, bool) {
	t.Helper()
	response := dnsRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []dnsNavigationPageState `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == "/dns" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestDNSArtifactServesTheMovedAPI proves the migrated domain, record and DDNS
// routes are answered by the artifact process.
func TestDNSArtifactServesTheMovedAPI(t *testing.T) {
	env := setupDNSExternalization(t)
	domainID := strconv.FormatUint(env.domain.ID, 10)

	list := dnsRequest(t, http.MethodGet, "/api/dns/domains", nil, env.token)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var payload struct {
		Data []struct {
			ID              uint64 `json:"id"`
			Domain          string `json:"domain"`
			DnsCredentialID uint64 `json:"dns_credential_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &payload))
	require.Len(t, payload.Data, 2)
	require.Equal(t, env.domain.Domain, payload.Data[0].Domain)
	require.Equal(t, env.credential.ID, payload.Data[0].DnsCredentialID)

	detail := dnsRequest(t, http.MethodGet, "/api/dns/domains/"+domainID, nil, env.token)
	require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
	require.Contains(t, detail.Body.String(), env.domain.Domain)

	ddns := dnsRequest(t, http.MethodGet, "/api/dns/ddns", nil, env.token)
	require.Equal(t, http.StatusOK, ddns.Code, ddns.Body.String())
	require.Contains(t, ddns.Body.String(), env.domain.Domain)
	require.Contains(t, ddns.Body.String(), "rec-1")

	ddnsDetail := dnsRequest(t, http.MethodGet, "/api/dns/domains/"+domainID+"/ddns", nil, env.token)
	require.Equal(t, http.StatusOK, ddnsDetail.Code, ddnsDetail.Body.String())
	require.Contains(t, ddnsDetail.Body.String(), "rec-1")

	// The record route is wired to the artifact. The seeded second credential
	// has no provider configuration, so the handler reports a domain error
	// without a network call instead of a module 404.
	records := dnsRequest(t, http.MethodGet,
		"/api/dns/domains/"+strconv.FormatUint(env.empty.ID, 10)+"/records", nil, env.token)
	require.NotEqual(t, http.StatusNotFound, records.Code, records.Body.String())
	require.Contains(t, records.Body.String(), "Invalid DNS credential configuration")

	createBody := []byte(`{"domain":"artifact.example.com","description":"artifact","dns_credential_id":` +
		strconv.FormatUint(env.credential.ID, 10) + `}`)
	created := dnsRequest(t, http.MethodPost, "/api/dns/domains", createBody, env.token)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	require.Contains(t, created.Body.String(), "artifact.example.com")
	var createdDomain model.DnsDomain
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createdDomain))
	require.NotZero(t, createdDomain.ID)
	var stored model.DnsDomain
	require.NoError(t, model.UseDB().Where("domain = ?", "artifact.example.com").First(&stored).Error)
	require.Equal(t, uint64(1), stored.Version)

	updateBody := []byte(`{"domain":"artifact.example.com","description":"updated","dns_credential_id":` +
		strconv.FormatUint(env.credential.ID, 10) + `}`)
	updated := dnsRequest(t, http.MethodPost,
		"/api/dns/domains/"+strconv.FormatUint(createdDomain.ID, 10), updateBody, env.token)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	require.NoError(t, model.UseDB().Where("id = ?", createdDomain.ID).First(&stored).Error)
	require.Equal(t, "updated", stored.Description)
	require.Equal(t, uint64(2), stored.Version)

	deleted := dnsRequest(t, http.MethodDelete,
		"/api/dns/domains/"+strconv.FormatUint(createdDomain.ID, 10), nil, env.token)
	require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	var count int64
	require.NoError(t, model.UseDB().Model(&model.DnsDomain{}).
		Where("id = ?", createdDomain.ID).Count(&count).Error)
	require.Zero(t, count)
}

// TestDNSRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated DNS prefix.
func TestDNSRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupDNSExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/dns/domains"},
			{http.MethodGet, "/api/dns/domains/1"},
			{http.MethodGet, "/api/dns/ddns"},
			{http.MethodPost, "/api/dns/domains"},
			{http.MethodDelete, "/api/dns/domains/1"},
		} {
			response := dnsRequest(t, target.method, target.path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestDNSSecureSessionAndDemoGatesStayAheadOfTheArtifact keeps the step-up and
// demo gates on the moved mutations: an OTP user without a secure session is
// refused before the dispatch, even after the artifact is uninstalled, and a
// demo instance refuses the mutation while leaving reads open.
func TestDNSSecureSessionAndDemoGatesStayAheadOfTheArtifact(t *testing.T) {
	env := setupDNSExternalization(t)
	body := []byte(`{"domain":"gate.example.com","description":"gate","dns_credential_id":` +
		strconv.FormatUint(env.credential.ID, 10) + `}`)
	requireGate := func() {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/api/dns/domains"},
			{http.MethodPost, "/api/dns/domains/1"},
			{http.MethodDelete, "/api/dns/domains/1"},
			{http.MethodPost, "/api/dns/domains/1/records"},
			{http.MethodPut, "/api/dns/domains/1/records/rec-1"},
			{http.MethodDelete, "/api/dns/domains/1/records/rec-1"},
			{http.MethodPut, "/api/dns/domains/1/ddns"},
			{http.MethodDelete, "/api/dns/domains/1/ddns"},
		} {
			response := dnsRequest(t, target.method, target.path, body, env.otpToken)
			require.Equal(t, http.StatusUnauthorized, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.Contains(t, response.Body.String(), "Secure Session ID is empty")
		}
	}
	requireGate()

	settings.NodeSettings.Demo = true
	require.Equal(t, http.StatusOK,
		dnsRequest(t, http.MethodGet, "/api/dns/domains", nil, env.token).Code,
		"demo mode must keep the DNS reads available")
	blocked := dnsRequest(t, http.MethodPost, "/api/dns/domains", body, env.token)
	require.Contains(t, blocked.Body.String(), "disabled in demo mode")
	settings.NodeSettings.Demo = false

	UninstallArtifactModule(t, "dns")
	requireGate()
	InstallArtifactModule(t, "dns-controller")
}

// TestDNSRouteHandlerSelectsWhoServes pins the wrapper selection: only a runtime
// node uses the core handler, while a local full core dispatches to the
// artifact.
func TestDNSRouteHandlerSelectsWhoServes(t *testing.T) {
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
			context.Request = httptest.NewRequest(http.MethodGet, "/api/dns/domains", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// TestDNSRuntimeNodeUsesTheCoreHandler proves a runtime node keeps the
// controller-served domain list even after the artifact is removed, while the
// local full core answers 404.
func TestDNSRuntimeNodeUsesTheCoreHandler(t *testing.T) {
	env := setupDNSExternalization(t)
	node := &model.Node{
		Name:    "dns-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)

	response := dnsNodeRequest(t, http.MethodGet, "/api/dns/domains", nil, env.token, node.ID)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), env.domain.Domain)

	UninstallArtifactModule(t, "dns")
	local := dnsRequest(t, http.MethodGet, "/api/dns/domains", nil, env.token)
	require.Equal(t, http.StatusNotFound, local.Code, local.Body.String())
	runtimeServed := dnsNodeRequest(t, http.MethodGet, "/api/dns/domains", nil, env.token, node.ID)
	require.Equal(t, http.StatusOK, runtimeServed.Code, runtimeServed.Body.String())
	require.Contains(t, runtimeServed.Body.String(), env.domain.Domain)

	InstallArtifactModule(t, "dns-controller")
}

// TestDNSChallengeRoutesStayCoreOwned pins the ownership boundary: the DNS-01
// challenge actions are registered by router/routers.go with their original
// secure-session gate, they never dispatch to the artifact, and they survive an
// artifact uninstall.
func TestDNSChallengeRoutesStayCoreOwned(t *testing.T) {
	env := setupDNSExternalization(t)
	challenges := []struct {
		path    string
		handler string
	}{
		{"/api/dns/challenge/present", "PresentDNSChallenge"},
		{"/api/dns/challenge/cleanup", "CleanupDNSChallenge"},
		{"/api/dns/challenge/check", "CheckDNSChallenge"},
	}
	assertCoreOwned := func() {
		for _, challenge := range challenges {
			handler := dnsRouteHandlerString(t, http.MethodPost, challenge.path)
			require.Contains(t, handler, challenge.handler,
				"%s must stay core-owned", challenge.path)
			require.NotContains(t, handler, "runtimeOrArtifact",
				"%s must not dispatch to the artifact", challenge.path)
			require.NotContains(t, handler, "DispatchLegacy",
				"%s must not dispatch to the artifact", challenge.path)

			names := dnsRouteHandlerNames(t, http.MethodPost, challenge.path, challenge.path)
			require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1",
				"%s lost its secure-session gate", challenge.path)
		}

		// The core handler runs and reports that the runtime dns-node executor
		// is unavailable in this fixture; a dispatch to the artifact would
		// answer 404 instead.
		response := dnsRequest(t, http.MethodPost, "/api/dns/challenge/present",
			[]byte(`{"domain":"router.example.com"}`), env.token)
		require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())

		manifestResponse := dnsRequest(t, http.MethodGet, "/api/plugins/dns", nil, env.token)
		require.Equal(t, http.StatusOK, manifestResponse.Code, manifestResponse.Body.String())
		var plugin struct {
			Manifest struct {
				LegacyRoutes []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
			} `json:"manifest"`
		}
		require.NoError(t, json.Unmarshal(manifestResponse.Body.Bytes(), &plugin))
		for _, route := range plugin.Manifest.LegacyRoutes {
			require.NotEqual(t, "/api/dns/challenge", route.Prefix)
			require.NotEqual(t, "/api/dns", route.Prefix,
				"the artifact must not claim the whole /api/dns tree while the challenge routes stay core-owned")
		}
	}
	assertCoreOwned()

	UninstallArtifactModule(t, "dns")
	// The manifest is gone with the artifact, so only the route ownership is
	// checked after the removal.
	for _, challenge := range challenges {
		handler := dnsRouteHandlerString(t, http.MethodPost, challenge.path)
		require.Contains(t, handler, challenge.handler,
			"%s must survive an artifact uninstall", challenge.path)
		require.NotContains(t, handler, "runtimeOrArtifact")
	}
	response := dnsRequest(t, http.MethodPost, "/api/dns/challenge/present",
		[]byte(`{"domain":"router.example.com"}`), env.token)
	require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
	InstallArtifactModule(t, "dns-controller")
}

// TestDNSModuleIsListedAsAnExternalModule checks the manifest, the page
// attribution and that no compiled dns builtin remains.
func TestDNSModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupDNSExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "dns", module.Manifest().Name, "dns is still compiled into the core")
	}

	response := dnsRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
				Features         []string          `json:"features"`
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
		if plugin.Manifest.Name != "dns" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "dns is still a builtin")
		require.ElementsMatch(t, []string{"http", "ui", "secrets"}, plugin.Manifest.Permissions)
		require.Equal(t, []string{"dns"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"settings"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["settings"])
		require.Equal(t, []string{"dns"}, plugin.Manifest.Features)
		require.Equal(t, []string{"/dns"}, plugin.Manifest.Pages)
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.ElementsMatch(t, []string{"/api/dns/domains", "/api/dns/ddns"}, prefixes,
			"the artifact must claim the CRUD prefixes only")
	}
	require.True(t, found, "the dns artifact is not registered")

	page, found := dnsNavigationPage(t, env.token)
	require.True(t, found, "the dns page is not attributed to the dns artifact")
	require.Equal(t, "dns", page.Module)
	require.True(t, page.Enabled)
}

// TestDNSArtifactRoutesKeepTheBuiltinGates audits the explicit core
// registration: every moved route stays behind the wrapper, reads keep only the
// group authentication and mutations keep the secure-session and demo gates the
// builtin mount applied.
func TestDNSArtifactRoutesKeepTheBuiltinGates(t *testing.T) {
	setupDNSExternalization(t)

	reads := []struct {
		method      string
		path        string
		requestPath string
	}{
		{http.MethodGet, "/api/dns/domains", "/api/dns/domains"},
		{http.MethodGet, "/api/dns/domains/:id", "/api/dns/domains/1"},
		{http.MethodGet, "/api/dns/domains/:id/records", "/api/dns/domains/1/records"},
		{http.MethodGet, "/api/dns/domains/:id/record-lines", "/api/dns/domains/1/record-lines"},
		{http.MethodGet, "/api/dns/domains/:id/ddns", "/api/dns/domains/1/ddns"},
		{http.MethodGet, "/api/dns/ddns", "/api/dns/ddns"},
	}
	for _, target := range reads {
		names := dnsRouteHandlerNames(t, target.method, target.path, target.requestPath)
		require.Contains(t, strings.Join(names, ","), "runtimeOrArtifact",
			"%s %s is not selected by the artifact wrapper", target.method, target.path)
		require.NotContains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1",
			"%s %s is a read and must keep only the group authentication", target.method, target.path)
		require.NotContains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RejectInDemo.func1",
			"%s %s is a read and must not refuse in demo mode", target.method, target.path)
	}

	mutations := []struct {
		method      string
		path        string
		requestPath string
	}{
		{http.MethodPost, "/api/dns/domains", "/api/dns/domains"},
		{http.MethodPost, "/api/dns/domains/:id", "/api/dns/domains/1"},
		{http.MethodDelete, "/api/dns/domains/:id", "/api/dns/domains/1"},
		{http.MethodPost, "/api/dns/domains/:id/records", "/api/dns/domains/1/records"},
		{http.MethodPut, "/api/dns/domains/:id/records/:record_id", "/api/dns/domains/1/records/rec-1"},
		{http.MethodDelete, "/api/dns/domains/:id/records/:record_id", "/api/dns/domains/1/records/rec-1"},
		{http.MethodPut, "/api/dns/domains/:id/ddns", "/api/dns/domains/1/ddns"},
		{http.MethodDelete, "/api/dns/domains/:id/ddns", "/api/dns/domains/1/ddns"},
	}
	for _, target := range mutations {
		names := dnsRouteHandlerNames(t, target.method, target.path, target.requestPath)
		require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RequireSecureSession.func1",
			"%s %s lost its secure-session gate", target.method, target.path)
		require.Contains(t, names, "github.com/0xJacky/Nginx-UI/internal/middleware.RejectInDemo.func1",
			"%s %s lost its demo refusal", target.method, target.path)
		require.Contains(t, strings.Join(names, ","), "runtimeOrArtifact",
			"%s %s is not selected by the artifact wrapper", target.method, target.path)
	}
}

// TestDNSModuleLifecycle covers disable, enable, remove, purge and reinstall.
// The artifact serves the moved API; a missing artifact is a 404 rather than a
// fallback to a compiled handler.
func TestDNSModuleLifecycle(t *testing.T) {
	env := setupDNSExternalization(t)
	status := func() int {
		return dnsRequest(t, http.MethodGet, "/api/dns/domains", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, dnsInstalledArtifact(t))

	response := dnsRequest(t, http.MethodPost, "/api/plugins/dns/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, dnsInstalledArtifact(t), "disabling a module must keep its artifact")
	page, found := dnsNavigationPage(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled dns module must hide the page")

	response = dnsRequest(t, http.MethodPost, "/api/plugins/dns/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = dnsRequest(t, http.MethodDelete, "/api/plugins/dns", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, dnsInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = dnsNavigationPage(t, env.token)
	require.False(t, found, "removing the dns module must hide the page")

	InstallArtifactModule(t, "dns-controller")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, dnsInstalledArtifact(t))
	page, found = dnsNavigationPage(t, env.token)
	require.True(t, found)
	require.True(t, page.Enabled)

	response = dnsRequest(t, http.MethodDelete, "/api/plugins/dns?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, dnsInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "dns-controller")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, dnsInstalledArtifact(t))
}
