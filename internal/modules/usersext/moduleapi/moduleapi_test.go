package moduleapi

import (
	"context"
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

	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	usersExtTestClientID = "users-ext-moduleapi-client"
	usersExtTestSubject  = "sso-subject-0001"
	usersExtTestState    = "nginx-ui-oidc_verify"
	usersExtTestKeyID    = "users-ext-moduleapi-key"
)

// usersExtFixture is the app.ini the artifact reads, the database it opens from
// its own connection, and a loopback OIDC provider for the callback.
type usersExtFixture struct {
	confPath   string
	database   string
	provider   *httptest.Server
	providerID string
}

// newTestOIDCProvider starts a loopback provider that signs an RS256 id_token
// carrying iss, aud, sub, exp and iat.
func newTestOIDCProvider(t *testing.T) *httptest.Server {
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
			"kid": usersExtTestKeyID,
			"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now()
		claims := jwt.MapClaims{
			"iss": srv.URL,
			"aud": usersExtTestClientID,
			"sub": usersExtTestSubject,
			"exp": now.Add(5 * time.Minute).Unix(),
			"iat": now.Unix(),
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = usersExtTestKeyID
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

// newUsersExtFixture creates a file-backed database and app.ini, because the
// artifact opens the controller database itself instead of sharing the test
// process's in-memory connection. The schema is created here, exactly like the
// core owns it: the artifact must not migrate.
func newUsersExtFixture(t *testing.T) *usersExtFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	previousConfPath := cSettings.ConfPath
	previousOIDC := *settings.OIDCSettings
	previousCasdoor := *settings.CasdoorSettings
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.ConfPath = previousConfPath
		*settings.OIDCSettings = previousOIDC
		*settings.CasdoorSettings = previousCasdoor
		model.Use(nil)
	})

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "usersext.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.AuthToken{}, &model.Passkey{}))
	require.NoError(t, db.Create(&model.User{
		Model: model.Model{ID: 1}, Name: usersExtTestSubject, Status: true, Language: "en",
	}).Error)

	provider := newTestOIDCProvider(t)
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = users-ext-moduleapi-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = usersext

[auth]
MFARequiredForSSO = false

[oidc]
Endpoint     = `+provider.URL+`
ClientId     = `+usersExtTestClientID+`
ClientSecret = test-client-secret
RedirectUri  = http://127.0.0.1:9000/

[casdoor]
Endpoint    = https://casdoor.example.com
ClientId    = casdoor-client
RedirectUri = http://127.0.0.1:9000/
Application = nginx-ui-app

[node]
Name = users-ext-moduleapi-test
Demo = false
`), 0o644))

	return &usersExtFixture{confPath: confPath, database: dbPath, provider: provider, providerID: usersExtTestClientID}
}

func TestNewRequiresAReadableConfiguration(t *testing.T) {
	_, err := New("")
	require.Error(t, err)
	require.Contains(t, err.Error(), ConfigPathEnv)

	_, err = New(filepath.Join(t.TempDir(), "missing.ini"))
	require.Error(t, err)
}

// TestNewRequiresTheExistingDatabase pins the initialization contract: the
// handlers read user, session and MFA records, so the artifact opens the
// database the core already created instead of migrating a new one.
func TestNewRequiresTheExistingDatabase(t *testing.T) {
	fixture := newUsersExtFixture(t)
	require.NoError(t, os.Remove(fixture.database))

	_, err := New(fixture.confPath)
	require.Error(t, err)
	require.NoFileExists(t, fixture.database)
}

// TestServerServesOIDCAndCasdoorIdentityRoutes proves the artifact answers the
// public identity surface from the installer-exported app.ini.
func TestServerServesOIDCAndCasdoorIdentityRoutes(t *testing.T) {
	fixture := newUsersExtFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	oidcURI := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/oidc_uri"})
	require.Equal(t, http.StatusOK, oidcURI.Status, string(oidcURI.Body))
	var oidcPayload struct {
		URI string `json:"uri"`
	}
	require.NoError(t, json.Unmarshal(oidcURI.Body, &oidcPayload))
	require.Contains(t, oidcPayload.URI, fixture.provider.URL+"/authorize")
	oidcCookies := oidcURI.HeaderValues.Values("Set-Cookie")
	require.Len(t, oidcCookies, 1)
	require.Contains(t, oidcCookies[0], "oidc_state=")

	casdoorURI := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/casdoor_uri"})
	require.Equal(t, http.StatusOK, casdoorURI.Status, string(casdoorURI.Body))
	var casdoorPayload struct {
		URI string `json:"uri"`
	}
	require.NoError(t, json.Unmarshal(casdoorURI.Body, &casdoorPayload))
	require.Contains(t, casdoorPayload.URI, "https://casdoor.example.com/login/oauth/authorize")
	casdoorCookies := casdoorURI.HeaderValues.Values("Set-Cookie")
	require.Len(t, casdoorCookies, 1)
	require.Contains(t, casdoorCookies[0], "casdoor_state=")

	// The callback is answered by the artifact too. Without a state cookie it
	// refuses before it would contact CASdoor.
	callback := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/casdoor_callback", Body: `{"code":"code","state":"state"}`,
	})
	require.Equal(t, http.StatusBadRequest, callback.Status, string(callback.Body))
	require.Contains(t, string(callback.Body), "State cookie not found")
}

// TestOIDCCallbackRelaysCookiesAndRedirect pins the login callback answer: the
// artifact exchanges the code with the provider, issues a session, clears the
// state cookie, sets the secure-session cookie and redirects. The envelope must
// keep the two Set-Cookie values apart and the Location intact.
func TestOIDCCallbackRelaysCookiesAndRedirect(t *testing.T) {
	fixture := newUsersExtFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	response := server.Serve(context.Background(), Params{
		Method: http.MethodGet,
		Path:   "/api/oidc_callback",
		Query:  url.Values{"code": {"test-code"}, "state": {usersExtTestState}}.Encode(),
		Headers: http.Header{
			"Cookie": {"oidc_state=" + usersExtTestState},
		},
	})
	require.Equal(t, http.StatusFound, response.Status, string(response.Body))

	location := response.HeaderValues.Get("Location")
	require.NotEmpty(t, location)
	// The SPA login URL carries the token in the fragment.
	require.Contains(t, location, "oidc_token=")

	// The handler clears the state cookie and EnsureSecureSessionCookie adds
	// the session-binding cookie. They must arrive as separate values.
	cookies := response.HeaderValues.Values("Set-Cookie")
	require.Len(t, cookies, 2, "%q", cookies)
	require.Contains(t, cookies[0], "oidc_state=")
	require.Contains(t, cookies[1], "secure_session")
	require.Contains(t, response.ContentType, "text/html")
}

// TestServeUnknownPathIsAnsweredByTheEngine keeps the artifact from answering a
// path it does not mount.
func TestServeUnknownPathIsAnsweredByTheEngine(t *testing.T) {
	fixture := newUsersExtFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/login"})
	require.Equal(t, http.StatusNotFound, response.Status)

	bad := server.Serve(context.Background(), Params{Path: "/api/oidc_uri"})
	require.Equal(t, http.StatusBadRequest, bad.Status)
}
