//go:build unembed

package router

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	modules "github.com/0xJacky/Nginx-UI/api/modules"
	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

const (
	usersExtRouterClientID = "users-ext-router-client"
	usersExtRouterSubject  = "sso-subject-router"
	usersExtRouterState    = "nginx-ui-oidc_verify"
	usersExtRouterKeyID    = "users-ext-router-key"
)

// usersExtRouterEnvironment bundles the file-backed controller database, the
// app.ini the artifact reads, the anonymous callback cookie state and a
// loopback OIDC provider for the login round trip.
type usersExtRouterEnvironment struct {
	confPath   string
	provider   *httptest.Server
	providerID string
	token      string
}

// newUsersExtRouterProvider starts a loopback OIDC provider that signs an RS256
// id_token. It runs in the controller test process; the artifact is a child
// process but reaches it over loopback.
func newUsersExtRouterProvider(t *testing.T) *httptest.Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	writeJSON := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                srv.URL,
			"authorization_endpoint":                srv.URL + "/authorize",
			"token_endpoint":                        srv.URL + "/token",
			"jwks_uri":                              srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []map[string]any{{
			"kty": "RSA",
			"alg": "RS256",
			"use": "sig",
			"kid": usersExtRouterKeyID,
			"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now()
		claims := jwt.MapClaims{
			"iss": srv.URL,
			"aud": usersExtRouterClientID,
			"sub": usersExtRouterSubject,
			"exp": now.Add(5 * time.Minute).Unix(),
			"iat": now.Unix(),
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = usersExtRouterKeyID
		signed, err := token.SignedString(key)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{
			"access_token": "test-access-token",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     signed,
		})
	})
	return srv
}

// setupUsersExtExternalization prepares a file-backed database because the
// artifact opens the controller database from its own process; the shared
// in-memory test database is not visible across processes. It also seeds a
// local account named after the provider subject, because an external identity
// maps onto a users-base record.
func setupUsersExtExternalization(t *testing.T) *usersExtRouterEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalWhitelist := settings.AuthSettings.IPWhiteList
	originalDemo := settings.NodeSettings.Demo
	originalOIDC := *settings.OIDCSettings
	originalCasdoor := *settings.CasdoorSettings
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.AuthSettings.IPWhiteList = originalWhitelist
		settings.NodeSettings.Demo = originalDemo
		*settings.OIDCSettings = originalOIDC
		*settings.CasdoorSettings = originalCasdoor
		model.Use(nil)
		// The first host construction starts the builtin storage providers
		// against whatever database is active. This test uses a throwaway file
		// database, so the host is dropped and the next test rebuilds it.
		plugins.ResetHostForTest()
	})
	cSettings.AppSettings.JwtSecret = "users-ext-router-test-secret"
	settings.AuthSettings.IPWhiteList = nil
	settings.NodeSettings.Demo = false

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	provider := newUsersExtRouterProvider(t)
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = users-ext-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = usersextrouter

[auth]
MFARequiredForSSO = false

[oidc]
Endpoint     = `+provider.URL+`
ClientId     = `+usersExtRouterClientID+`
ClientSecret = test-client-secret
RedirectUri  = http://127.0.0.1:9000/

[casdoor]
Endpoint    = https://casdoor.example.com
ClientId    = casdoor-client
RedirectUri = http://127.0.0.1:9000/
Application = nginx-ui-app

[node]
Name = users-ext-router-test
Demo = false
`), 0o644))
	cSettings.ConfPath = confPath

	// The core handler and the artifact both read the process-wide database;
	// the artifact opens the same file from its own process. Register the core
	// models first so the tables exist, exactly like the kernel does.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "usersextrouter.db")))
	model.Use(database)
	query.Init(database)

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   usersExtRouterSubject,
		Status: true, Language: "en",
	}
	require.NoError(t, database.Create(currentUser).Error)
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)

	InstallArtifactModule(t, "users-ext")
	return &usersExtRouterEnvironment{
		confPath: confPath, provider: provider,
		providerID: usersExtRouterClientID, token: payload.Token,
	}
}

// usersExtRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be retained asynchronously.
func usersExtRequest(t *testing.T, method, path string, body []byte, headers http.Header) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

func usersExtJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())
	return payload
}

// TestUsersExtArtifactServesTheMovedPublicRoutes proves all five public identity
// routes are answered by the artifact for an anonymous caller: they moved off
// the builtin mount and need no session because the provider redirects the
// browser back before one exists.
func TestUsersExtArtifactServesTheMovedPublicRoutes(t *testing.T) {
	env := setupUsersExtExternalization(t)

	casdoorURI := usersExtRequest(t, http.MethodGet, "/api/casdoor_uri", nil, nil)
	require.Equal(t, http.StatusOK, casdoorURI.Code, casdoorURI.Body.String())
	require.Contains(t, casdoorURI.Body.String(), "https://casdoor.example.com/login/oauth/authorize")
	require.NotEmpty(t, casdoorURI.Header().Values("Set-Cookie"))

	oidcURI := usersExtRequest(t, http.MethodGet, "/api/oidc_uri", nil, nil)
	require.Equal(t, http.StatusOK, oidcURI.Code, oidcURI.Body.String())
	var oidcPayload struct {
		URI string `json:"uri"`
	}
	require.NoError(t, json.Unmarshal(oidcURI.Body.Bytes(), &oidcPayload), oidcURI.Body.String())
	require.Contains(t, oidcPayload.URI, env.provider.URL+"/authorize")
	require.NotEmpty(t, oidcURI.Header().Values("Set-Cookie"))

	// The CASdoor callback is served by the artifact as well. Without the state
	// cookie it refuses before contacting CASdoor.
	casdoorCallback := usersExtRequest(t, http.MethodPost, "/api/casdoor_callback",
		[]byte(`{"code":"code","state":"state"}`), nil)
	require.Equal(t, http.StatusBadRequest, casdoorCallback.Code, casdoorCallback.Body.String())
	require.Contains(t, casdoorCallback.Body.String(), "State cookie not found")

	// A missing code is a redirect for the GET callback and a JSON error for
	// the POST callback, which proves both methods reach the artifact.
	oidcGet := usersExtRequest(t, http.MethodGet, "/api/oidc_callback", nil, nil)
	require.Equal(t, http.StatusFound, oidcGet.Code, oidcGet.Body.String())
	require.Contains(t, oidcGet.Header().Get("Location"), "sso_error")
	oidcPost := usersExtRequest(t, http.MethodPost, "/api/oidc_callback", []byte(`{}`), nil)
	require.Equal(t, http.StatusBadRequest, oidcPost.Code, oidcPost.Body.String())
	require.Contains(t, oidcPost.Body.String(), "Missing code or state")
}

// TestUsersExtCallbackRelaysMultipleCookiesAndRedirect is the header contract
// at the core boundary: the callback answers 302 with a Location and two
// Set-Cookie lines, and the dispatcher must relay them without joining the
// cookies with commas.
func TestUsersExtCallbackRelaysMultipleCookiesAndRedirect(t *testing.T) {
	setupUsersExtExternalization(t)

	response := usersExtRequest(t, http.MethodGet,
		"/api/oidc_callback?"+url.Values{"code": {"test-code"}, "state": {usersExtRouterState}}.Encode(),
		nil, http.Header{"Cookie": {"oidc_state=" + usersExtRouterState}})
	require.Equal(t, http.StatusFound, response.Code, response.Body.String())

	location := response.Header().Get("Location")
	require.NotEmpty(t, location)
	// The SPA login URL carries the token in the fragment.
	require.Contains(t, location, "oidc_token=")

	cookies := response.Header().Values("Set-Cookie")
	require.Len(t, cookies, 2, "%q", cookies)
	require.Contains(t, cookies[0], "oidc_state=")
	require.Contains(t, cookies[1], "secure_session")
	require.Contains(t, response.Header().Get("Content-Type"), "text/html")
}

// TestUsersExtManifestClaimsOnlyThePublicRoutes pins the artifact contract: it
// keeps the users-base dependency, asks for http only, renders no page and
// claims exactly the moved public prefixes.
func TestUsersExtManifestClaimsOnlyThePublicRoutes(t *testing.T) {
	env := setupUsersExtExternalization(t)

	response := usersExtRequest(t, http.MethodGet, "/api/plugins/users-ext", nil,
		http.Header{"Authorization": {"Bearer " + env.token}})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	var payload struct {
		Manifest struct {
			Name         string   `json:"name"`
			Runtime      string   `json:"runtime"`
			Builtin      bool     `json:"builtin"`
			Permissions  []string `json:"permissions"`
			Dependencies []string `json:"dependencies"`
			Features     []string `json:"features"`
			Pages        []string `json:"pages"`
			LegacyRoutes []struct {
				Prefix string `json:"prefix"`
			} `json:"legacy_routes"`
		} `json:"manifest"`
		Enabled bool `json:"enabled"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())

	require.Equal(t, "users-ext", payload.Manifest.Name)
	require.Equal(t, "worker", payload.Manifest.Runtime)
	require.False(t, payload.Manifest.Builtin)
	require.True(t, payload.Enabled)
	require.Equal(t, []string{"http"}, payload.Manifest.Permissions)
	require.Equal(t, []string{"users-base"}, payload.Manifest.Dependencies)
	require.Empty(t, payload.Manifest.Features)
	require.Empty(t, payload.Manifest.Pages)
	prefixes := make([]string, 0, len(payload.Manifest.LegacyRoutes))
	for _, route := range payload.Manifest.LegacyRoutes {
		prefixes = append(prefixes, route.Prefix)
	}
	require.ElementsMatch(t,
		[]string{"/api/casdoor_uri", "/api/casdoor_callback", "/api/oidc_uri", "/api/oidc_callback"},
		prefixes)

}

// TestUsersExtPublicDispatchIsControllerLocal pins the selected-node rule: a
// browser login callback belongs to the controller that issued the state
// cookie, so a runtime node selected for the request must not divert it. The
// dispatcher is called directly because the public group has no proxy
// middleware that would set the runtime context.
func TestUsersExtPublicDispatchIsControllerLocal(t *testing.T) {
	setupUsersExtExternalization(t)
	// InitRouter installs the local module runner the dispatcher uses. The
	// public group itself has no proxy middleware that would set a node.
	cosyRouter.Init()
	InitRouter()

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/casdoor_uri", nil)
	nodecontext.Set(context, &model.Node{Model: model.Model{ID: 7}, Kind: model.NodeKindRuntime})

	modules.DispatchPublicLegacy(context)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

// TestUsersExtArtifactRemovalAnswers404WithoutCoreFallback proves the public
// login surface depends on the artifact: once removed, every moved route 404s
// instead of falling back to a compiled-in handler. Reinstalling restores it.
func TestUsersExtArtifactRemovalAnswers404WithoutCoreFallback(t *testing.T) {
	env := setupUsersExtExternalization(t)
	auth := http.Header{"Authorization": {"Bearer " + env.token}}

	publicRoutes := []struct{ method, path string }{
		{http.MethodGet, "/api/casdoor_uri"},
		{http.MethodPost, "/api/casdoor_callback"},
		{http.MethodGet, "/api/oidc_uri"},
		{http.MethodGet, "/api/oidc_callback"},
		{http.MethodPost, "/api/oidc_callback"},
	}
	requirePublic404 := func() {
		for _, target := range publicRoutes {
			response := usersExtRequest(t, target.method, target.path, nil, nil)
			require.Equal(t, http.StatusNotFound, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"module route not found"}`, response.Body.String())
		}
	}

	// A disabled artifact is no different from a missing one: the route is not
	// claimed and the public login surface answers 404.
	disabled := usersExtRequest(t, http.MethodPost, "/api/plugins/users-ext/disable", nil, auth)
	require.Equal(t, http.StatusOK, disabled.Code, disabled.Body.String())
	requirePublic404()

	reinstalled := usersExtRequest(t, http.MethodPost, "/api/plugins/users-ext/install", nil, auth)
	require.Equal(t, http.StatusOK, reinstalled.Code, reinstalled.Body.String())
	restored := usersExtRequest(t, http.MethodGet, "/api/casdoor_uri", nil, nil)
	require.Equal(t, http.StatusOK, restored.Code, restored.Body.String())

	// An uninstall removes the artifact files; the five routes still 404 and a
	// reinstall is the recovery path.
	UninstallArtifactModule(t, "users-ext")
	requirePublic404()

	InstallArtifactModule(t, "users-ext")
	restored = usersExtRequest(t, http.MethodGet, "/api/casdoor_uri", nil, nil)
	require.Equal(t, http.StatusOK, restored.Code, restored.Body.String())
}
