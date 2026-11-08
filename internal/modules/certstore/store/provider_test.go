package certstore_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	certstorestore "github.com/0xJacky/Nginx-UI/internal/modules/certstore/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newStore(t *testing.T) (*storage.Broker, *gorm.DB) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	broker := storage.NewBroker()
	require.NoError(t, certstorestore.Initialize(db, broker))
	return broker, db
}

func TestCertificateListFiltersAndSecrets(t *testing.T) {
	broker, db := newStore(t)
	first := &model.Cert{
		Name: "example.com", Domains: []string{"example.com"}, Filename: "example.conf",
		SSLCertificatePath: "/etc/nginx/ssl/example.crt", SSLCertificateKeyPath: "/etc/nginx/ssl/example.key",
		KeyType: certcrypto.EC256, Status: model.CertStatusSuccess,
		Resource: &model.CertificateResource{PrivateKey: []byte("private"), Certificate: []byte("cert")},
	}
	second := &model.Cert{
		Name: "other.org", Domains: []string{"other.org"}, Filename: "other.conf",
		SSLCertificatePath: "/etc/nginx/ssl/other.crt", SSLCertificateKeyPath: "/etc/nginx/ssl/other.key",
		KeyType: certcrypto.EC256, Status: model.CertStatusSuccess,
	}
	require.NoError(t, db.Create(first).Error)
	require.NoError(t, db.Create(second).Error)

	all, total, err := certstorestore.List(context.Background(), 1, 10, certstorestore.Filters{})
	require.NoError(t, err)
	require.Equal(t, int64(2), total)
	require.Len(t, all, 2)

	byName, total, err := certstorestore.List(context.Background(), 1, 10, certstorestore.Filters{NameLike: "example"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, "example.com", byName[0].Name)
	require.Equal(t, "private", string(byName[0].Resource.PrivateKey))

	byDomain, total, err := certstorestore.List(context.Background(), 1, 10, certstorestore.Filters{DomainLike: "other.org"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, "other.org", byDomain[0].Name)

	byID, total, err := certstorestore.List(context.Background(), 1, 10, certstorestore.Filters{IDs: []uint64{first.ID}})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, first.ID, byID[0].ID)

	got, err := certstorestore.Get(context.Background(), first.ID)
	require.NoError(t, err)
	require.Equal(t, "cert", string(got.Resource.Certificate))

	broker.Grant("plain", certstorestore.Collection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), certstorestore.Collection, mustID(first.ID))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestCertificateProviderDisable(t *testing.T) {
	_, _ = newStore(t)
	certstorestore.Disable()
	_, _, err := certstorestore.List(context.Background(), 1, 10, certstorestore.Filters{})
	require.ErrorIs(t, err, certstorestore.ErrDisabled)
}

func mustID(id uint64) string {
	return fmt.Sprintf("%d", id)
}

func TestCertificateVersionedWrites(t *testing.T) {
	broker, db := newStore(t)
	record := &model.Cert{
		Name: "example.com", Domains: []string{"example.com"}, Filename: "example.conf",
		SSLCertificatePath: "/etc/nginx/ssl/example.crt", SSLCertificateKeyPath: "/etc/nginx/ssl/example.key",
		KeyType:  certcrypto.EC256,
		Status:   model.CertStatusPending,
		Resource: &model.CertificateResource{PrivateKey: []byte("old-key"), Certificate: []byte("old-cert")},
	}
	require.NoError(t, db.Create(record).Error)

	got, err := certstorestore.Get(context.Background(), record.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), got.Version)

	got.Status = model.CertStatusFailure
	got.LastError = "boom"
	updated, err := certstorestore.PutCertificate(context.Background(), got)
	require.NoError(t, err)
	require.Equal(t, uint64(2), updated.Version)

	replaced := &model.CertificateResource{PrivateKey: []byte("new-key"), Certificate: []byte("new-cert")}
	final, err := certstorestore.UpdateCertificate(context.Background(), record.ID, func(certModel *model.Cert) {
		certModel.Status = model.CertStatusSuccess
		certModel.LastError = ""
		certModel.Resource = replaced
	})
	require.NoError(t, err)
	require.Equal(t, uint64(3), final.Version)
	require.Equal(t, model.CertStatusSuccess, final.Status)
	require.Equal(t, "new-cert", string(final.Resource.Certificate))

	// A stale version is rejected.
	stale, err := certstorestore.Get(context.Background(), record.ID)
	require.NoError(t, err)
	stale.Version = 1
	_, err = certstorestore.PutCertificate(context.Background(), stale)
	require.Error(t, err)

	found, err := certstorestore.FindCertificate(context.Background(), "example.conf", []string{"EC256"})
	require.NoError(t, err)
	require.NotNil(t, found)
	require.Equal(t, record.ID, found.ID)
	missing, err := certstorestore.FindCertificate(context.Background(), "missing.conf", []string{"EC256"})
	require.NoError(t, err)
	require.Nil(t, missing)

	broker.Grant("plain-writer", certstorestore.Collection)
	plain, err := broker.Client("plain-writer", nil)
	require.NoError(t, err)
	recordWithSecrets, err := plain.Get(context.Background(), certstorestore.Collection, strconv.FormatUint(record.ID, 10))
	require.NoError(t, err)
	require.Nil(t, recordWithSecrets.Secrets)
}
