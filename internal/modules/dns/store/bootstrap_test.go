package dnsstore_test

import (
	"context"
	"testing"

	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// TestBootstrapRegistersTheCoreProvider proves the kernel bootstrap registers
// the DNS domain provider on the process-wide broker without a migration. The
// DNS-01 challenge actions, the DDNS cron runner and the runtime-node fallback
// read through it even when the dns controller artifact is disabled or removed.
func TestBootstrapRegistersTheCoreProvider(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.DnsCredential{}, &model.DnsDomain{}))
	model.Use(db)
	t.Cleanup(func() {
		dnsstore.Disable()
		model.Use(nil)
	})

	require.NoError(t, dnsstore.Bootstrap())

	credential := &model.DnsCredential{
		Name: "core-bootstrap", Provider: "cloudflare", ProviderCode: "cloudflare",
	}
	require.NoError(t, db.Create(credential).Error)
	domain := &model.DnsDomain{
		Domain: "core-bootstrap.example.com", Description: "core bootstrap",
		DnsCredentialID: credential.ID, Version: 1,
	}
	require.NoError(t, db.Create(domain).Error)

	domains, total, err := dnsstore.List(context.Background(), 1, 10, dnsstore.Filters{})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, domains, 1)
	require.Equal(t, domain.Domain, domains[0].Domain)
}

// TestBootstrapRequiresADatabase keeps the kernel warning path honest: a boot
// without a database reports ErrUnavailable instead of panicking.
func TestBootstrapRequiresADatabase(t *testing.T) {
	model.Use(nil)
	t.Cleanup(func() { model.Use(nil) })
	require.ErrorIs(t, dnsstore.Bootstrap(), dnsstore.ErrUnavailable)
}
