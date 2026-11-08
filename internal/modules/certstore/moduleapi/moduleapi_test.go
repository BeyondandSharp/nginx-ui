package moduleapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// certificateFixture is one certificate record plus the PEM pair a handler can
// read under the configured nginx directory.
type certificateFixture struct {
	db      *gorm.DB
	cert    *model.Cert
	certPEM []byte
	keyPEM  []byte
}

// newCertificateFixture creates a file-backed database and app.ini, because
// the artifact opens the controller database itself instead of sharing the
// test process's in-memory connection.
func newCertificateFixture(t *testing.T) (*certificateFixture, string) {
	t.Helper()
	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	sslDir := filepath.Join(nginxDir, "ssl")
	require.NoError(t, os.MkdirAll(sslDir, 0o755))

	certPEM, keyPEM := generateCertificatePair(t)
	certPath := filepath.Join(sslDir, "example.pem")
	keyPath := filepath.Join(sslDir, "example-private.pem")
	require.NoError(t, os.WriteFile(certPath, certPEM, 0o644))
	require.NoError(t, os.WriteFile(keyPath, keyPEM, 0o600))

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = moduleapi-test-secret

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
Name = moduleapi-test
Demo = false
`), 0o644))

	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "certstore.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	cert := &model.Cert{
		Name: "moduleapi.example.com", Domains: []string{"moduleapi.example.com"},
		Filename: "moduleapi.conf", AutoCert: model.AutoCertEnabled,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		KeyType:               "P256",
	}
	require.NoError(t, db.Create(cert).Error)
	return &certificateFixture{db: db, cert: cert, certPEM: certPEM, keyPEM: keyPEM}, confPath
}

// generateCertificatePair returns a self-signed certificate and its PKCS#8
// private key. The handlers only inspect the PEM type.
func generateCertificatePair(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "moduleapi.example.com"},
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

// schemaSnapshot returns the schema rows of the fixture database. The artifact
// must leave them untouched: it opens the existing database and never runs a
// migration.
func schemaSnapshot(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		Type string
		Name string
		SQL  string
	}
	require.NoError(t, db.Raw("SELECT type, name, sql FROM sqlite_master ORDER BY type, name").Scan(&rows).Error)
	snapshot := make([]string, 0, len(rows))
	for _, row := range rows {
		snapshot = append(snapshot, row.Type+" "+row.Name+" "+row.SQL)
	}
	return snapshot
}

func TestNewRequiresAReadableConfiguration(t *testing.T) {
	_, err := New("")
	require.Error(t, err)
	require.Contains(t, err.Error(), ConfigPathEnv)

	_, err = New(filepath.Join(t.TempDir(), "missing.ini"))
	require.Error(t, err)
}

// TestServerServesTheCertificateAPI proves the artifact process can answer the
// migrated handlers from a copy of the controller database and app.ini.
func TestServerServesTheCertificateAPI(t *testing.T) {
	fixture, confPath := newCertificateFixture(t)
	before := schemaSnapshot(t, fixture.db)

	server, err := New(confPath)
	require.NoError(t, err)

	list := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/certs"})
	require.Equal(t, http.StatusOK, list.Status, string(list.Body))
	require.Contains(t, list.ContentType, "application/json")
	var payload struct {
		Data []struct {
			ID   uint64 `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body, &payload))
	require.Len(t, payload.Data, 1)
	require.Equal(t, fixture.cert.Name, payload.Data[0].Name)

	// The artifact reads through the same certificate provider as the core, so
	// the domain filter keeps matching the JSON domain list.
	filtered := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/certs", Query: "domain=moduleapi",
	})
	require.Equal(t, http.StatusOK, filtered.Status, string(filtered.Body))
	require.NoError(t, json.Unmarshal(filtered.Body, &payload))
	require.Len(t, payload.Data, 1)
	require.Equal(t, fixture.cert.Name, payload.Data[0].Name)

	detail := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/certs/" + strconv.FormatUint(fixture.cert.ID, 10),
	})
	require.Equal(t, http.StatusOK, detail.Status, string(detail.Body))
	var certificate struct {
		Name              string `json:"name"`
		SSLCertificate    string `json:"ssl_certificate"`
		SSLCertificateKey string `json:"ssl_certificate_key"`
	}
	require.NoError(t, json.Unmarshal(detail.Body, &certificate))
	require.Equal(t, fixture.cert.Name, certificate.Name)
	require.Equal(t, string(fixture.certPEM), certificate.SSLCertificate)
	require.Equal(t, string(fixture.keyPEM), certificate.SSLCertificateKey)

	// A read-only service token keeps the certificate but never receives the
	// stored private key; the core forwards that rule as action data.
	readOnly := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/certs/" + strconv.FormatUint(fixture.cert.ID, 10),
		ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, readOnly.Status, string(readOnly.Body))
	require.NotContains(t, string(readOnly.Body), "PRIVATE KEY")
	require.Contains(t, string(readOnly.Body), settings.RedactedSensitiveValue)

	// A read-only token also stays outside the secure-session write gate.
	write := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/certs", Body: "{}", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusForbidden, write.Status, string(write.Body))
	require.JSONEq(t, `{"message":"Service token write scope is required"}`, string(write.Body))

	// The artifact applied no schema migration while serving the requests.
	require.Equal(t, before, schemaSnapshot(t, fixture.db))
}

// TestServerUnknownPathAnswersNotFound keeps a misrouted action from looking
// successful.
func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	_, confPath := newCertificateFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/module-api/cert-store/unknown"})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
}
