package dnsstore_test

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newStore(t *testing.T) (*storage.Broker, *gorm.DB) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "dns-domain-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.DnsCredential{}, &model.DnsDomain{}))
	broker := storage.NewBroker()
	require.NoError(t, dnsstore.Initialize(db, broker))
	return broker, db
}

func TestDomainListFiltersAndSecrets(t *testing.T) {
	broker, db := newStore(t)
	credential := &model.DnsCredential{
		Name: "cf", Provider: "cloudflare", ProviderCode: "cloudflare",
		Config: &certdns.Config{Name: "cloudflare", Code: "cloudflare",
			Configuration: &certdns.Configuration{Credentials: map[string]string{"api_token": "token"}}},
	}
	require.NoError(t, db.Create(credential).Error)
	primary := &model.DnsDomain{Domain: "example.com", Description: "primary", DnsCredentialID: credential.ID}
	other := &model.DnsDomain{Domain: "other.org", Description: "secondary", DnsCredentialID: credential.ID}
	require.NoError(t, db.Create(primary).Error)
	require.NoError(t, db.Create(other).Error)

	byDescription, total, err := dnsstore.List(context.Background(), 1, 10, dnsstore.Filters{DescriptionLike: "prim"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, byDescription, 1)
	require.Equal(t, "example.com", byDescription[0].Domain)
	require.NotNil(t, byDescription[0].DnsCredential)
	require.NotNil(t, byDescription[0].DnsCredential.Config)
	require.Equal(t, "token", byDescription[0].DnsCredential.Config.Configuration.Credentials["api_token"])

	byTerm, total, err := dnsstore.List(context.Background(), 1, 10, dnsstore.Filters{DomainTerms: []string{"other"}})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, "other.org", byTerm[0].Domain)

	got, err := dnsstore.Get(context.Background(), primary.ID)
	require.NoError(t, err)
	require.Equal(t, "primary", got.Description)
	require.NotNil(t, got.DnsCredential.Config)

	broker.Grant("plain", dnsstore.Collection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), dnsstore.Collection, strconv.FormatUint(primary.ID, 10))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestDomainProviderDisable(t *testing.T) {
	_, _ = newStore(t)
	dnsstore.Disable()
	_, _, err := dnsstore.List(context.Background(), 1, 10, dnsstore.Filters{})
	require.ErrorIs(t, err, dnsstore.ErrDisabled)
}

func TestDomainVersionedWrites(t *testing.T) {
	broker, db := newStore(t)
	credential := &model.DnsCredential{Name: "cf", Provider: "cloudflare", ProviderCode: "cloudflare"}
	require.NoError(t, db.Create(credential).Error)
	domain := &model.DnsDomain{Domain: "example.com", Description: "primary", DnsCredentialID: credential.ID}
	require.NoError(t, db.Create(domain).Error)

	updated, err := dnsstore.UpdateDnsDomain(context.Background(), domain.ID, func(item *model.DnsDomain) {
		item.DDNSConfig = &model.DDNSConfig{Enabled: true, IntervalSeconds: 300}
	})
	require.NoError(t, err)
	require.Equal(t, uint64(2), updated.Version)
	require.NotNil(t, updated.DDNSConfig)
	require.True(t, updated.DDNSConfig.Enabled)

	cleared, err := dnsstore.UpdateDnsDomain(context.Background(), domain.ID, func(item *model.DnsDomain) {
		item.DDNSConfig = nil
	})
	require.NoError(t, err)
	require.Equal(t, uint64(3), cleared.Version)
	require.Nil(t, cleared.DDNSConfig)

	broker.Grant("plain-writer", dnsstore.Collection)
	plain, err := broker.Client("plain-writer", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), dnsstore.Collection, strconv.FormatUint(domain.ID, 10))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestDomainDelete(t *testing.T) {
	_, db := newStore(t)
	credential := &model.DnsCredential{Name: "cf", Provider: "cloudflare", ProviderCode: "cloudflare"}
	require.NoError(t, db.Create(credential).Error)
	domain := &model.DnsDomain{Domain: "delete.example.com", DnsCredentialID: credential.ID}
	require.NoError(t, db.Create(domain).Error)

	require.NoError(t, dnsstore.DeleteDnsDomain(context.Background(), domain.ID))
	_, err := dnsstore.Get(context.Background(), domain.ID)
	require.Error(t, err)
}
