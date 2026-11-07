package cert

import (
	"path/filepath"
	"testing"

	certstorestore "github.com/0xJacky/Nginx-UI/internal/modules/certstore/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMarkCertStatusThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-status-key"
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
		Name: "example.com", Domains: []string{"example.com"}, Filename: "example.conf",
		Status:   model.CertStatusPending,
		Resource: &model.CertificateResource{PrivateKey: []byte("old-key"), Certificate: []byte("old-cert")},
	}
	require.NoError(t, db.Create(record).Error)

	resource := &model.CertificateResource{PrivateKey: []byte("new-key"), Certificate: []byte("new-cert")}
	MarkCertSuccess(record.ID, "/etc/nginx/ssl/new.crt", "/etc/nginx/ssl/new.key", resource, "shortlived")

	var stored model.Cert
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, model.CertStatusSuccess, stored.Status)
	require.Empty(t, stored.LastError)
	require.Equal(t, "/etc/nginx/ssl/new.crt", stored.SSLCertificatePath)
	require.Equal(t, "shortlived", stored.Profile)
	require.Equal(t, "new-cert", string(stored.Resource.Certificate))
	require.Equal(t, uint64(2), stored.Version)

	MarkCertFailure(record.ID, "boom")
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, model.CertStatusFailure, stored.Status)
	require.Equal(t, "boom", stored.LastError)
	// The failed renewal must keep the previously issued material.
	require.Equal(t, "new-cert", string(stored.Resource.Certificate))
	require.Equal(t, uint64(3), stored.Version)
}

func TestMarkCertStatusFallsBackWithoutProvider(t *testing.T) {
	certstorestore.Disable()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-status-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })
	record := &model.Cert{Name: "fallback", Filename: "fallback.conf", Status: model.CertStatusPending}
	require.NoError(t, db.Create(record).Error)
	previousDB := model.UseDB()
	model.Use(db)
	t.Cleanup(func() { model.Use(previousDB) })

	MarkCertFailure(record.ID, "fallback error")
	var stored model.Cert
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, model.CertStatusFailure, stored.Status)
	require.Equal(t, "fallback error", stored.LastError)
}
