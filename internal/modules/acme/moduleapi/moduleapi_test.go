package moduleapi

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const acmeTestCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

// acmeFixture is one ACME account and one DNS credential plus the database the
// artifact opens from its own connection.
type acmeFixture struct {
	db         *gorm.DB
	user       *model.AcmeUser
	credential *model.DnsCredential
}

// newAcmeFixture creates a file-backed database and app.ini, because the
// artifact opens the controller database itself instead of sharing the test
// process's in-memory connection. The crypto secret is set before the records
// are written so gorm's AES serializer encrypts the stored secrets.
func newAcmeFixture(t *testing.T) (*acmeFixture, string) {
	t.Helper()
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = acmeTestCryptoSecret
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = acme-moduleapi-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = acme

[crypto]
Secret = `+acmeTestCryptoSecret+`

[node]
Name = acme-moduleapi-test
Demo = false
`), 0o644))

	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "acme.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AcmeUser{}, &model.DnsCredential{}))

	user := &model.AcmeUser{
		Name: "moduleapi-account", Email: "moduleapi@example.com",
		CADir:    "https://acme.example/dir",
		EABKeyID: "eab-key-id", EABHMACKey: "eab-hmac-key",
		Key: model.PrivateKey{X: big.NewInt(11), Y: big.NewInt(22), D: big.NewInt(33)},
	}
	require.NoError(t, db.Create(user).Error)
	credential := &model.DnsCredential{
		Name: "moduleapi-cloudflare", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": "api-token-secret"}},
		},
	}
	require.NoError(t, db.Create(credential).Error)
	return &acmeFixture{db: db, user: user, credential: credential}, confPath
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

// TestServerServesTheAcmeAPI proves the artifact process can answer the
// migrated account, DNS credential and DNS provider handlers from a copy of the
// controller database and app.ini.
func TestServerServesTheAcmeAPI(t *testing.T) {
	fixture, confPath := newAcmeFixture(t)
	before := schemaSnapshot(t, fixture.db)

	server, err := New(confPath)
	require.NoError(t, err)

	accounts := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/acme_users"})
	require.Equal(t, http.StatusOK, accounts.Status, string(accounts.Body))
	require.Contains(t, accounts.ContentType, "application/json")
	var accountList struct {
		Data []struct {
			ID    uint64 `json:"id"`
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(accounts.Body, &accountList))
	require.Len(t, accountList.Data, 1)
	require.Equal(t, fixture.user.Name, accountList.Data[0].Name)
	require.Equal(t, fixture.user.ID, accountList.Data[0].ID)

	detail := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/acme_users/" + strconv.FormatUint(fixture.user.ID, 10),
	})
	require.Equal(t, http.StatusOK, detail.Status, string(detail.Body))
	require.Contains(t, string(detail.Body), fixture.user.Email)
	require.Contains(t, string(detail.Body), "eab-key-id")

	credentials := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/dns_credentials"})
	require.Equal(t, http.StatusOK, credentials.Status, string(credentials.Body))
	var credentialList struct {
		Data []struct {
			ID           uint64 `json:"id"`
			Name         string `json:"name"`
			ProviderCode string `json:"provider_code"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(credentials.Body, &credentialList))
	require.Len(t, credentialList.Data, 1)
	require.Equal(t, fixture.credential.Name, credentialList.Data[0].Name)

	credential := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns_credentials/" + strconv.FormatUint(fixture.credential.ID, 10),
	})
	require.Equal(t, http.StatusOK, credential.Status, string(credential.Body))
	require.Contains(t, string(credential.Body), "api-token-secret")

	providers := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/certificate/dns_providers",
	})
	require.Equal(t, http.StatusOK, providers.Status, string(providers.Body))
	require.Contains(t, string(providers.Body), "cloudflare")

	provider := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/certificate/dns_provider/cloudflare",
	})
	require.Equal(t, http.StatusOK, provider.Status, string(provider.Body))
	require.Contains(t, string(provider.Body), "cloudflare")

	// A read-only service token keeps the account but never receives the EAB
	// credentials; the core forwards that rule as action data.
	readOnlyAccount := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/acme_users/" + strconv.FormatUint(fixture.user.ID, 10),
		ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, readOnlyAccount.Status, string(readOnlyAccount.Body))
	require.NotContains(t, string(readOnlyAccount.Body), "eab-key-id")
	require.NotContains(t, string(readOnlyAccount.Body), "eab-hmac-key")

	readOnlyCredential := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/dns_credentials/" + strconv.FormatUint(fixture.credential.ID, 10),
		ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, readOnlyCredential.Status, string(readOnlyCredential.Body))
	require.NotContains(t, string(readOnlyCredential.Body), "api-token-secret")
	require.NotContains(t, string(readOnlyCredential.Body), `"config"`)

	// A read-only token also stays outside the secure-session write gate.
	write := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/dns_credentials", Body: "{}", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusForbidden, write.Status, string(write.Body))
	require.JSONEq(t, `{"message":"Service token write scope is required"}`, string(write.Body))

	// The artifact applied no schema migration while serving the requests.
	require.Equal(t, before, schemaSnapshot(t, fixture.db))
}

// TestServerUnknownPathAnswersNotFound keeps a misrouted action from looking
// successful.
func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	_, confPath := newAcmeFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/module-api/acme/unknown"})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
}
