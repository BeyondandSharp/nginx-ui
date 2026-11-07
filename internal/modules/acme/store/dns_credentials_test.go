package acmestore_test

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	acmestore "github.com/0xJacky/Nginx-UI/internal/modules/acme/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newDnsStore(t *testing.T) (*storage.Broker, *gorm.DB) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "dns-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.DnsCredential{}))
	broker := storage.NewBroker()
	require.NoError(t, acmestore.InitializeDnsCredentials(db, broker))
	return broker, db
}

func TestDnsCredentialListFiltersAndSecrets(t *testing.T) {
	broker, db := newDnsStore(t)
	credential := &model.DnsCredential{
		Name: "cloudflare-main", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{
			Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": "token"}},
		},
	}
	other := &model.DnsCredential{Name: "route53", Provider: "route53", ProviderCode: "route53"}
	require.NoError(t, db.Create(credential).Error)
	require.NoError(t, db.Create(other).Error)

	items, total, err := acmestore.ListDnsCredentials(context.Background(), 1, 10, acmestore.DnsCredentialFilters{NameLike: "cloud"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	require.Equal(t, "cloudflare-main", items[0].Name)
	require.NotNil(t, items[0].Config)
	require.Equal(t, "token", items[0].Config.Configuration.Credentials["api_token"])

	byProvider, total, err := acmestore.ListDnsCredentials(context.Background(), 1, 10, acmestore.DnsCredentialFilters{Provider: "route53"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, "route53", byProvider[0].Name)

	got, err := acmestore.GetDnsCredential(context.Background(), credential.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Config)
	require.Equal(t, "token", got.Config.Configuration.Credentials["api_token"])

	broker.Grant("plain", acmestore.DnsCredentialCollection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), acmestore.DnsCredentialCollection, strconv.FormatUint(credential.ID, 10))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestDnsCredentialProviderDisable(t *testing.T) {
	_, _ = newDnsStore(t)
	acmestore.DisableDnsCredentials()
	_, _, err := acmestore.ListDnsCredentials(context.Background(), 1, 10, acmestore.DnsCredentialFilters{})
	require.ErrorIs(t, err, acmestore.ErrDisabled)
}
