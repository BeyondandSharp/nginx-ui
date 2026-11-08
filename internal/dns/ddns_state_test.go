package dns

import (
	"context"
	"path/filepath"
	"testing"

	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestSaveAndDeleteDDNSConfigThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "ddns-state-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.DnsCredential{}, &model.DnsDomain{}))
	broker := storage.NewBroker()
	require.NoError(t, dnsstore.Initialize(db, broker))
	previousDB := model.UseDB()
	previousQuery := *query.Q
	model.Use(db)
	query.Init(db)
	t.Cleanup(func() {
		dnsstore.Disable()
		model.Use(previousDB)
		*query.Q = previousQuery
	})

	credential := &model.DnsCredential{Name: "cf", Provider: "cloudflare", ProviderCode: "cloudflare"}
	require.NoError(t, db.Create(credential).Error)
	domain := &model.DnsDomain{Domain: "example.com", DnsCredentialID: credential.ID}
	require.NoError(t, db.Create(domain).Error)

	cfg := &model.DDNSConfig{Enabled: true, IntervalSeconds: 300}
	require.NoError(t, saveDDNSConfig(context.Background(), domain.ID, cfg))

	var stored model.DnsDomain
	require.NoError(t, db.First(&stored, domain.ID).Error)
	require.NotNil(t, stored.DDNSConfig)
	require.True(t, stored.DDNSConfig.Enabled)
	require.Equal(t, uint64(2), stored.Version)

	service := NewService()
	require.NoError(t, service.DeleteDDNSConfig(context.Background(), domain.ID))
	require.NoError(t, db.First(&stored, domain.ID).Error)
	require.Nil(t, stored.DDNSConfig)
	require.Equal(t, uint64(3), stored.Version)
}
