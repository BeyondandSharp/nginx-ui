package acme

import (
	"context"
	"testing"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	acmestore "github.com/0xJacky/Nginx-UI/internal/modules/acme/store"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// TestBootstrapRegistersTheACMEStoreProviders proves the core can read the ACME
// account and DNS credential stores without the management artifact: issuance
// and the runtime-node fallback depend on this bootstrap.
func TestBootstrapRegistersTheACMEStoreProviders(t *testing.T) {
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "acme-bootstrap-test-key"
	t.Cleanup(func() {
		acmestore.Disable()
		acmestore.DisableDnsCredentials()
		settings.CryptoSettings.Secret = previousSecret
		model.Use(nil)
	})

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AcmeUser{}, &model.DnsCredential{}))
	model.Use(db)
	user := &model.AcmeUser{
		Name: "bootstrap-account", Email: "bootstrap@example.com",
		EABKeyID: "bootstrap-kid", EABHMACKey: "bootstrap-hmac",
	}
	require.NoError(t, db.Create(user).Error)
	credential := &model.DnsCredential{
		Name: "bootstrap-cloudflare", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": "bootstrap-token"}},
		},
	}
	require.NoError(t, db.Create(credential).Error)

	require.NoError(t, Bootstrap())

	gotUser, err := acmestore.Get(context.Background(), user.ID)
	require.NoError(t, err)
	require.Equal(t, "bootstrap-account", gotUser.Name)
	require.Equal(t, "bootstrap-hmac", gotUser.EABHMACKey)

	gotCredential, err := acmestore.GetDnsCredential(context.Background(), credential.ID)
	require.NoError(t, err)
	require.NotNil(t, gotCredential.Config)
	require.Equal(t, "bootstrap-token", gotCredential.Config.Configuration.Credentials["api_token"])
}
