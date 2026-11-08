package cert

import (
	"path/filepath"
	"testing"
	"time"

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

	renewedAt := time.Now().Truncate(time.Second)
	updateAutoRenewStatus(&stored, renewedAt, "renew failed")
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.NotNil(t, stored.LastAutoRenewAt)
	require.Equal(t, renewedAt.Unix(), stored.LastAutoRenewAt.Unix())
	require.Equal(t, "renew failed", stored.LastAutoRenewError)
	require.Equal(t, uint64(4), stored.Version)

	checkedAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	nextRenewAt := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	updateAutoRenewSchedule(&stored, checkedAt, &nextRenewAt, "fingerprint", true)
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.NotNil(t, stored.NextAutoRenewAt)
	require.Equal(t, nextRenewAt.Unix(), stored.NextAutoRenewAt.Unix())
	require.Equal(t, "fingerprint", stored.AutoRenewScheduleFingerprint)
	require.Equal(t, uint64(5), stored.Version)

	clearAutoRenewSchedule(&stored)
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Nil(t, stored.NextAutoRenewAt)
	require.Nil(t, stored.LastRenewalInfoCheckAt)
	require.Empty(t, stored.AutoRenewScheduleFingerprint)
	require.Equal(t, uint64(6), stored.Version)

	notifiedAt := time.Now().Truncate(time.Second)
	notAfter := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Second)
	updateExpiryNotificationState(&stored, notAfter, expiryStageNotice, notifiedAt)
	require.NoError(t, db.First(&stored, record.ID).Error)
	require.Equal(t, string(expiryStageNotice), stored.LastExpiryNotifyStage)
	require.NotNil(t, stored.LastExpiryNotifyAt)
	require.Equal(t, uint64(7), stored.Version)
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

func TestPersistCertDraftThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-draft-key"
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

	existing := &model.Cert{
		Name: "old.example.com", Filename: "site.conf", KeyType: certcrypto.EC256,
		Status:   model.CertStatusSuccess,
		Resource: &model.CertificateResource{PrivateKey: []byte("key"), Certificate: []byte("cert")},
	}
	require.NoError(t, db.Create(existing).Error)

	payload := &ConfigPayload{
		ServerName:      []string{"new.example.com"},
		ChallengeMethod: "http01",
		Profile:         "shortlived",
		KeyType:         certcrypto.EC256,
	}
	draft, err := PersistCertDraft("site.conf", payload)
	require.NoError(t, err)
	require.Equal(t, model.CertStatusPending, draft.Status)
	require.Empty(t, draft.LastError)
	require.Equal(t, []string{"new.example.com"}, draft.Domains)

	var stored model.Cert
	require.NoError(t, db.First(&stored, existing.ID).Error)
	require.Equal(t, model.CertStatusPending, stored.Status)
	require.Equal(t, "shortlived", stored.Profile)
	require.Equal(t, uint64(2), stored.Version)
	require.Equal(t, "cert", string(stored.Resource.Certificate))

	freshPayload := &ConfigPayload{
		ServerName:      []string{"fresh.example.com"},
		ChallengeMethod: "http01",
		KeyType:         certcrypto.EC256,
	}
	fresh, err := PersistCertDraft("fresh.conf", freshPayload)
	require.NoError(t, err)
	require.NotZero(t, fresh.ID)
	require.Equal(t, model.CertStatusPending, fresh.Status)
	require.Equal(t, []string{"fresh.example.com"}, fresh.Domains)
	var created model.Cert
	require.NoError(t, db.First(&created, fresh.ID).Error)
	require.Equal(t, "fresh.conf", created.Filename)
	require.Equal(t, uint64(2), created.Version)
}

func TestSweepStalePendingThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "sweep-key"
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

	pendingA := &model.Cert{Name: "a", Filename: "a.conf", Status: model.CertStatusPending}
	pendingB := &model.Cert{Name: "b", Filename: "b.conf", Status: model.CertStatusPending}
	success := &model.Cert{Name: "c", Filename: "c.conf", Status: model.CertStatusSuccess}
	for _, record := range []*model.Cert{pendingA, pendingB, success} {
		require.NoError(t, db.Create(record).Error)
	}

	require.NoError(t, SweepStalePending())
	for _, id := range []uint64{pendingA.ID, pendingB.ID} {
		var stored model.Cert
		require.NoError(t, db.First(&stored, id).Error)
		require.Equal(t, model.CertStatusFailure, stored.Status)
		require.Equal(t, "Server restarted during issuance", stored.LastError)
		require.Equal(t, uint64(2), stored.Version)
	}
	var untouched model.Cert
	require.NoError(t, db.First(&untouched, success.ID).Error)
	require.Equal(t, model.CertStatusSuccess, untouched.Status)
	require.Equal(t, uint64(1), untouched.Version)
}
