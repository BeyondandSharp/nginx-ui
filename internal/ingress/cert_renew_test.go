package ingress

import (
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	certstorestore "github.com/0xJacky/Nginx-UI/internal/modules/certstore/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestKeepCertRenewedThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "ingress-cert-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	broker := storage.NewBroker()
	require.NoError(t, certstorestore.Initialize(db, broker))
	previousDB := model.UseDB()
	model.Use(db)
	t.Cleanup(func() {
		certstorestore.Disable()
		model.Use(previousDB)
	})

	record := &model.Cert{
		Name: "ingress.example.com", Filename: "ingress.conf", Status: model.CertStatusSuccess,
		AutoCert: model.AutoCertDisabled,
	}
	require.NoError(t, db.Create(record).Error)
	payload := &cert.ConfigPayload{
		SSLCertificatePath: "/tmp/ingress/fullchain.cer", SSLCertificateKeyPath: "/tmp/ingress/key.pem",
	}

	require.NoError(t, keepCertRenewed(record, payload))
	var stored model.Cert
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, model.AutoCertEnabled, stored.AutoCert)
	require.Equal(t, "/tmp/ingress/fullchain.cer", stored.SSLCertificatePath)
	require.Equal(t, "/tmp/ingress/key.pem", stored.SSLCertificateKeyPath)
	require.Equal(t, uint64(2), stored.Version)

	// A reconciled record needs no further write.
	require.NoError(t, keepCertRenewed(&stored, payload))
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, uint64(2), stored.Version)
}
