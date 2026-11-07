package site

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

func TestCertificateDeploymentStateThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "deployment-state-key"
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
		Name: "example.com", Filename: "example.conf", Status: model.CertStatusSuccess,
		Resource: &model.CertificateResource{PrivateKey: []byte("key"), Certificate: []byte("cert")},
	}
	require.NoError(t, db.Create(record).Error)

	persistCertificateDeploymentIssue(record, "issue-hash")

	var stored model.Cert
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, "issue-hash", stored.LastDeploymentIssueHash)
	require.NotNil(t, stored.LastDeploymentIssueNotifyAt)
	require.Equal(t, uint64(2), stored.Version)
	require.Equal(t, "cert", string(stored.Resource.Certificate))

	clearCertificateDeploymentIssue(&stored)
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Empty(t, stored.LastDeploymentIssueHash)
	require.Nil(t, stored.LastDeploymentIssueNotifyAt)
	require.Equal(t, uint64(3), stored.Version)
	require.Equal(t, "cert", string(stored.Resource.Certificate))
}
