//go:build unembed

package router

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/cert"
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

// certStoreTestEnvironment bundles the file-backed controller database, the
// app.ini the artifact reads and the seeded certificate record.
type certStoreTestEnvironment struct {
	user     *model.User
	token    string
	confPath string
	cert     *model.Cert
}

// setupCertStoreExternalization prepares a file-backed database because the
// artifact opens the controller database from its own process; the shared
// in-memory test database is not visible across processes. app.ini carries the
// same database name and nginx directory, so the artifact resolves both the
// way the kernel does.
func setupCertStoreExternalization(t *testing.T) *certStoreTestEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalDemo := settings.NodeSettings.Demo
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.NodeSettings.Demo = originalDemo
		model.Use(nil)
	})
	cSettings.AppSettings.JwtSecret = "cert-store-router-test-secret"
	settings.NodeSettings.Demo = false

	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	sslDir := filepath.Join(nginxDir, "ssl")
	require.NoError(t, os.MkdirAll(sslDir, 0o755))
	certPEM, keyPEM := certStoreCertificatePair(t)
	certPath := filepath.Join(sslDir, "example.pem")
	keyPath := filepath.Join(sslDir, "example-private.pem")
	require.NoError(t, os.WriteFile(certPath, certPEM, 0o644))
	require.NoError(t, os.WriteFile(keyPath, keyPEM, 0o600))

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = cert-store-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = certstore

[crypto]
Secret = 4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8

[nginx]
ConfigDir     = `+nginxDir+`
AccessLogPath = `+filepath.Join(nginxDir, "access.log")+`
ErrorLogPath  = `+filepath.Join(nginxDir, "error.log")+`
PIDPath       = `+filepath.Join(dir, "nginx.pid")+`

[node]
Name = cert-store-router-test
Demo = false
`), 0o644))

	// The core handler the runtime fallback calls uses the generic cosy layer,
	// which reads the process-wide database cosy.InitDB installs. Register the
	// core models first so the tables exist, exactly like the kernel does.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "certstore.db")))
	model.Use(database)
	query.Init(database)

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   "admin",
		Status: true,
	}
	require.NoError(t, database.Create(currentUser).Error)
	cert := &model.Cert{
		Name: "artifact.example.com", Domains: []string{"artifact.example.com"},
		Filename: "artifact.conf", AutoCert: model.AutoCertEnabled,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		KeyType:               "P256",
	}
	require.NoError(t, database.Create(cert).Error)

	cSettings.ConfPath = confPath
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	InstallArtifactModule(t, "cert-store")
	return &certStoreTestEnvironment{
		user: currentUser, token: payload.Token, confPath: confPath, cert: cert,
	}
}

// certStoreCertificatePair returns a self-signed certificate and its PKCS#8
// private key for the download endpoint.
func certStoreCertificatePair(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "artifact.example.com"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

// certStoreRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be reused asynchronously.
func certStoreRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return certStoreNodeRequest(t, method, path, body, token, 0)
}

func certStoreNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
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

// TestCertDownloadUsesTheCertificateNodeModule proves POST
// /api/certs/:id/download is registered on the certificate node module instead
// of the cert-store controller artifact. The local module is not installed in
// this fixture, so the strict answer is 409 with the module name; the artifact
// would have exported the seeded certificate instead.
func TestCertDownloadUsesTheCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPost, "/api/certs/:id/download"),
		"nodehttp.ServeDownload")

	download := certStoreRequest(t, http.MethodPost,
		"/api/certs/"+strconv.FormatUint(env.cert.ID, 10)+"/download",
		[]byte(`{"format":"crt"}`), env.token)
	require.Equal(t, http.StatusConflict, download.Code, download.Body.String())
	require.Contains(t, download.Body.String(), "cert-store-node")
	require.NotContains(t, download.Body.String(), "-----BEGIN CERTIFICATE-----")
}

// TestCertReadRoutesUseTheCertificateNodeModule proves GET /api/certs and
// GET /api/certs/:id are registered on the certificate node module instead of
// the cert-store controller artifact. The local module is not installed in this
// fixture, so the strict answer is 409 with the module name; the artifact would
// have returned the seeded certificate instead.
func TestCertReadRoutesUseTheCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodGet, "/api/certs"), "nodehttp.ServeList")
	require.Contains(t, certStoreRouteHandlerString(t, http.MethodGet, "/api/certs/:id"), "nodehttp.ServeGet")

	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/certs"},
		{http.MethodGet, "/api/certs/" + strconv.FormatUint(env.cert.ID, 10)},
	} {
		response := certStoreRequest(t, target.method, target.path, nil, env.token)
		require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), "cert-store-node")
		require.NotContains(t, response.Body.String(), env.cert.Name)
	}
}

// TestCertImportUsesTheLocalCertificateNodeModule proves POST /api/cert_import
// is registered on the certificate node module instead of the cert-store
// controller artifact. Import is local-node only: the controller resolves the
// existing pair on its own filesystem and the local node module records it. The
// local module is not installed in this fixture, so the strict answer is 409
// with the module name; the artifact would otherwise have imported the pair as
// a controller certificate row.
func TestCertImportUsesTheLocalCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPost, "/api/cert_import"),
		"nodehttp.ServeImport")

	// The import handler resolves the pair through the controller nginx
	// directory, so point the process-wide setting at the fixture too.
	nginxDir := filepath.Dir(filepath.Dir(env.cert.SSLCertificatePath))
	originalConfigDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = nginxDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = originalConfigDir
	})

	body, err := json.Marshal(map[string]any{
		"name":                     "imported.example.com",
		"ssl_certificate_path":     env.cert.SSLCertificatePath,
		"ssl_certificate_key_path": env.cert.SSLCertificateKeyPath,
		"key_type":                 "P256",
	})
	require.NoError(t, err)

	before := certStoreControllerCertificateCount(t)
	response := certStoreRequest(t, http.MethodPost, "/api/cert_import", body, env.token)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "cert-store-node")
	require.NotContains(t, response.Body.String(), "-----BEGIN PRIVATE KEY-----")
	require.Equal(t, before, certStoreControllerCertificateCount(t),
		"the import route wrote a controller certificate row")
	var imported int64
	require.NoError(t, model.UseDB().Model(&model.Cert{}).
		Where("name = ?", "imported.example.com").Count(&imported).Error)
	require.Zero(t, imported, "the import route reached the cert-store controller artifact")

	// The seeded controller row survives even though the import failed.
	stored, err := query.Cert.FirstByID(env.cert.ID)
	require.NoError(t, err, "the import route removed the seeded controller row")
	require.Equal(t, env.cert.Name, stored.Name)
}

// TestCertSyncUsesTheLocalCertificateNodeModule proves PUT /api/cert_sync is
// registered on the certificate node module instead of the cert-store
// controller artifact. Sync is local-node only: the controller validates the
// supplied pair and asks the local node module to record it. The local module is
// not installed in this fixture, so the strict answer is 409 with the module
// name; the artifact would otherwise have written a controller certificate row.
func TestCertSyncUsesTheLocalCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPut, "/api/cert_sync"),
		"nodehttp.ServeSync")

	// The handler validates the pair against the controller nginx directory, so
	// point the process-wide setting at the fixture and replicate the seeded
	// pair through the route.
	nginxDir := filepath.Dir(filepath.Dir(env.cert.SSLCertificatePath))
	originalConfigDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = nginxDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = originalConfigDir
	})
	certPEM, err := os.ReadFile(env.cert.SSLCertificatePath)
	require.NoError(t, err)
	keyPEM, err := os.ReadFile(env.cert.SSLCertificateKeyPath)
	require.NoError(t, err)
	body, err := json.Marshal(cert.SyncCertificatePayload{
		Name:                  "sync.example.com",
		SSLCertificatePath:    env.cert.SSLCertificatePath,
		SSLCertificateKeyPath: env.cert.SSLCertificateKeyPath,
		SSLCertificate:        string(certPEM),
		SSLCertificateKey:     string(keyPEM),
		KeyType:               "P256",
	})
	require.NoError(t, err)

	before := certStoreControllerCertificateCount(t)
	response := certStoreRequest(t, http.MethodPut, "/api/cert_sync", body, env.token)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "cert-store-node")
	require.NotContains(t, response.Body.String(), "-----BEGIN PRIVATE KEY-----")
	require.Equal(t, before, certStoreControllerCertificateCount(t),
		"the sync route wrote a controller certificate row")
	var synced int64
	require.NoError(t, model.UseDB().Model(&model.Cert{}).
		Where("name = ?", "sync.example.com").Count(&synced).Error)
	require.Zero(t, synced, "the sync route reached the cert-store controller artifact")

	// The seeded controller row survives even though the sync failed.
	stored, err := query.Cert.FirstByID(env.cert.ID)
	require.NoError(t, err, "the sync route removed the seeded controller row")
	require.Equal(t, env.cert.Name, stored.Name)
}

// TestCertWriteRoutesUseTheCertificateNodeModule proves POST /api/certs and
// POST /api/certs/:id are registered on the certificate node module instead of
// the cert-store controller artifact. The local module is not installed in this
// fixture, so the strict answer is 409 with the module name; the artifact would
// otherwise have written a controller certificate row.
func TestCertWriteRoutesUseTheCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPost, "/api/certs"),
		"nodehttp.ServeCreate")
	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPost, "/api/certs/:id"),
		"nodehttp.ServeUpdate")

	sslDir := filepath.Dir(env.cert.SSLCertificatePath)
	addBody, err := json.Marshal(map[string]any{
		"name":                     "added.example.com",
		"domains":                  []string{"added.example.com"},
		"filename":                 "added.conf",
		"ssl_certificate_path":     filepath.Join(sslDir, "added.pem"),
		"ssl_certificate_key_path": filepath.Join(sslDir, "added.key"),
		"auto_cert":                model.AutoCertEnabled,
	})
	require.NoError(t, err)

	before := certStoreControllerCertificateCount(t)
	addResponse := certStoreRequest(t, http.MethodPost, "/api/certs", addBody, env.token)
	require.Equal(t, http.StatusConflict, addResponse.Code, addResponse.Body.String())
	require.Contains(t, addResponse.Body.String(), "cert-store-node")
	require.Equal(t, before, certStoreControllerCertificateCount(t),
		"the add route wrote a controller certificate row")
	var added int64
	require.NoError(t, model.UseDB().Model(&model.Cert{}).
		Where("name = ?", "added.example.com").Count(&added).Error)
	require.Zero(t, added, "the add route reached the cert-store controller artifact")

	modifyBody, err := json.Marshal(map[string]any{
		"name":                     "modified.example.com",
		"filename":                 "modified.conf",
		"ssl_certificate_path":     env.cert.SSLCertificatePath,
		"ssl_certificate_key_path": env.cert.SSLCertificateKeyPath,
	})
	require.NoError(t, err)

	modifyResponse := certStoreRequest(t, http.MethodPost,
		"/api/certs/"+strconv.FormatUint(env.cert.ID, 10), modifyBody, env.token)
	require.Equal(t, http.StatusConflict, modifyResponse.Code, modifyResponse.Body.String())
	require.Contains(t, modifyResponse.Body.String(), "cert-store-node")

	// The modify route never reads or writes the controller row, so the seeded
	// name survives even though the write failed.
	stored, err := query.Cert.FirstByID(env.cert.ID)
	require.NoError(t, err, "the certificate modify reached the controller artifact")
	require.Equal(t, env.cert.Name, stored.Name)
}

// certStoreControllerCertificateCount returns the number of controller
// certificate rows. The write routes must never change it.
func certStoreControllerCertificateCount(t *testing.T) int64 {
	t.Helper()
	var count int64
	require.NoError(t, model.UseDB().Model(&model.Cert{}).Count(&count).Error)
	return count
}

// TestCertDeleteUsesTheCertificateNodeModule proves DELETE /api/certs/:id is
// registered on the certificate node module instead of the cert-store
// controller artifact. The local module is not installed in this fixture, so
// the strict answer is 409 with the module name; the artifact would otherwise
// have deleted the controller row.
func TestCertDeleteUsesTheCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodDelete, "/api/certs/:id"),
		"nodehttp.ServeDelete")

	response := certStoreRequest(t, http.MethodDelete,
		"/api/certs/"+strconv.FormatUint(env.cert.ID, 10), nil, env.token)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "cert-store-node")

	// The controller artifact never saw the request, so the controller row is
	// intact even though the delete failed.
	stored, err := query.Cert.FirstByID(env.cert.ID)
	require.NoError(t, err, "the certificate delete reached the controller artifact and removed the row")
	require.Equal(t, env.cert.Name, stored.Name)
}

// TestSelfSignedRoutesUseTheCertificateNodeModule proves POST
// /api/self_signed_cert and POST /api/self_signed_cert/:id are registered on the
// certificate node module instead of the cert-store controller artifact. The
// local module is not installed in this fixture, so the strict answer is 409
// with the module name; the artifact would otherwise have written a controller
// certificate row.
func TestSelfSignedRoutesUseTheCertificateNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)

	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPost, "/api/self_signed_cert"),
		"nodehttp.ServeSelfSignedCreate")
	require.Contains(t, certStoreRouteHandlerString(t, http.MethodPost, "/api/self_signed_cert/:id"),
		"nodehttp.ServeSelfSignedModify")

	body, err := json.Marshal(map[string]any{
		"name":          "selfsigned.example.com",
		"domains":       []string{"selfsigned.example.com"},
		"ip_addresses":  []string{"127.0.0.1"},
		"key_type":      "P256",
		"validity_days": 30,
	})
	require.NoError(t, err)

	before := certStoreControllerCertificateCount(t)
	createResponse := certStoreRequest(t, http.MethodPost, "/api/self_signed_cert", body, env.token)
	require.Equal(t, http.StatusConflict, createResponse.Code, createResponse.Body.String())
	require.Contains(t, createResponse.Body.String(), "cert-store-node")
	require.NotContains(t, createResponse.Body.String(), "-----BEGIN PRIVATE KEY-----")
	require.Equal(t, before, certStoreControllerCertificateCount(t),
		"the self-signed create route wrote a controller certificate row")
	var created int64
	require.NoError(t, model.UseDB().Model(&model.Cert{}).
		Where("name = ?", "selfsigned.example.com").Count(&created).Error)
	require.Zero(t, created, "the self-signed create route reached the cert-store controller artifact")

	modifyResponse := certStoreRequest(t, http.MethodPost,
		"/api/self_signed_cert/"+strconv.FormatUint(env.cert.ID, 10), body, env.token)
	require.Equal(t, http.StatusConflict, modifyResponse.Code, modifyResponse.Body.String())
	require.Contains(t, modifyResponse.Body.String(), "cert-store-node")
	require.Equal(t, before, certStoreControllerCertificateCount(t),
		"the self-signed modify route wrote a controller certificate row")

	// The modify route never reads or writes the controller row, so the seeded
	// name survives even though the write failed.
	stored, err := query.Cert.FirstByID(env.cert.ID)
	require.NoError(t, err, "the self-signed modify reached the controller artifact")
	require.Equal(t, env.cert.Name, stored.Name)
}

// TestCertStoreRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated certificate prefix.
func TestCertStoreRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupCertStoreExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/certs"},
			{http.MethodGet, "/api/certs/1"},
			{http.MethodPost, "/api/certs/1/download"},
			{http.MethodPost, "/api/certs"},
			{http.MethodPost, "/api/certs/1"},
			{http.MethodDelete, "/api/certs/1"},
		} {
			response := certStoreRequest(t, target.method, target.path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestCertStoreRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core handler, while a local full core dispatches to the
// artifact. The artifact handler never runs for a runtime node and the core
// handler never runs for a full node.
func TestCertStoreRouteHandlerSelectsWhoServes(t *testing.T) {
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
			context.Request = httptest.NewRequest(http.MethodGet, "/api/certs", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// TestCertStoreRuntimeNodeUsesTheNodeModule proves a runtime node read asks
// that node's certificate module instead of the controller artifact or table.
// The unreachable agent URL makes the module unavailable, so the strict answer
// is 409 naming the module; the old controller-served view or the artifact's
// full list would both have answered 200.
func TestCertStoreRuntimeNodeUsesTheNodeModule(t *testing.T) {
	env := setupCertStoreExternalization(t)
	node := &model.Node{
		Name:    "cert-store-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)

	response := certStoreNodeRequest(t, http.MethodGet, "/api/certs", nil, env.token, node.ID)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "cert-store-node")
	require.NotContains(t, response.Body.String(), env.cert.Name)
}

// TestCertStoreRevocationStaysCoreOwned pins the WebSocket route ownership: the
// revocation endpoint is registered explicitly in router/routers.go, not
// claimed from the artifact, and survives an uninstall.
func TestCertStoreRevocationStaysCoreOwned(t *testing.T) {
	env := setupCertStoreExternalization(t)
	require.Contains(t, certStoreRouteHandlerString(t, http.MethodGet, "/api/certs/:id/revoke"), "RevokeCert")

	UninstallArtifactModule(t, "cert-store")
	cosyRouter.Init()
	InitRouter()
	require.Contains(t, certStoreRouteHandlerString(t, http.MethodGet, "/api/certs/:id/revoke"), "RevokeCert")

	// A plain GET reaches the core upgrader, which answers 400 for a missing
	// WebSocket handshake rather than the module dispatcher's 502/404.
	response := certStoreRequest(t, http.MethodGet, "/api/certs/"+strconv.FormatUint(env.cert.ID, 10)+"/revoke", nil, env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())

	InstallArtifactModule(t, "cert-store")
}

func certStoreRouteHandlerString(t *testing.T, method, path string) string {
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

// certStoreInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func certStoreInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "cert-store", "1.0.0", artifactModuleName("cert-store"))
}

func certStoreNavigationPage(t *testing.T, token string) (page *struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}, found bool) {
	t.Helper()
	response := certStoreRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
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
		if payload.Pages[index].Path == "/certificates" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestCertStoreModuleIsListedAsAnExternalModule checks the manifest, the page
// attribution and that no compiled cert-store builtin remains.
func TestCertStoreModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupCertStoreExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "cert-store", module.Manifest().Name, "cert-store is still compiled into the core")
	}

	response := certStoreRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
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
		if plugin.Manifest.Name != "cert-store" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "cert-store is still a builtin")
		require.Contains(t, plugin.Manifest.Permissions, "http")
		require.Contains(t, plugin.Manifest.Permissions, "ui")
		require.Equal(t, []string{"certificates"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"files"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["files"])
		require.Equal(t, []string{"certificates"}, plugin.Manifest.Features)
		require.Equal(t, []string{"/certificates"}, plugin.Manifest.Pages)
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		// The record/file routes moved to cert-store-node; the artifact only
		// claims its read-only auxiliary prefixes.
		require.ElementsMatch(t, []string{
			"/api/cert_recommendation",
			"/api/cert_discover_new",
			"/api/cert_parse_archive",
		}, prefixes)
	}
	require.True(t, found, "the cert-store artifact is not registered")

	page, found := certStoreNavigationPage(t, env.token)
	require.True(t, found, "the certificate page is not attributed to the cert-store artifact")
	require.Equal(t, "cert-store", page.Module)
	require.True(t, page.Enabled)
}

// TestCertStoreModuleLifecycle covers disable, enable, remove, purge and
// reinstall. The artifact serves the migrated prefix; a missing artifact is a
// 404 rather than a fallback to a compiled handler.
func TestCertStoreModuleLifecycle(t *testing.T) {
	env := setupCertStoreExternalization(t)
	// The record reads and the file download moved to the certificate node
	// module, so artifact availability is observed through a route the artifact
	// still owns.
	status := func() int {
		return certStoreRequest(t, http.MethodPost,
			"/api/cert_recommendation", []byte(`{"domains":[]}`), env.token).Code
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, certStoreInstalledArtifact(t))

	response := certStoreRequest(t, http.MethodPost, "/api/plugins/cert-store/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, certStoreInstalledArtifact(t), "disabling a module must keep its artifact")
	page, found := certStoreNavigationPage(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled cert-store module must hide the page")

	response = certStoreRequest(t, http.MethodPost, "/api/plugins/cert-store/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = certStoreRequest(t, http.MethodDelete, "/api/plugins/cert-store", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, certStoreInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = certStoreNavigationPage(t, env.token)
	require.False(t, found, "removing the cert-store module must hide the page")
	// The revocation WebSocket is core-owned and survives the removal.
	require.Contains(t, certStoreRouteHandlerString(t, http.MethodGet, "/api/certs/:id/revoke"), "RevokeCert")

	InstallArtifactModule(t, "cert-store")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, certStoreInstalledArtifact(t))
	page, found = certStoreNavigationPage(t, env.token)
	require.True(t, found)
	require.True(t, page.Enabled)

	response = certStoreRequest(t, http.MethodDelete, "/api/plugins/cert-store?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, certStoreInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "cert-store")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, certStoreInstalledArtifact(t))
}
