package cert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/noderenewal"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newAutoCertTestDB opens a throwaway controller database for the renewal cron
// tests. The tests in this package do not run in parallel because model.Use and
// query globals are process-wide.
func newAutoCertTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalDB := model.UseDB()
	originalNotification := query.Notification
	originalExternalNotify := query.ExternalNotify
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "auto-cert-dispatch-test-secret"
	originalConfigDir := settings.NginxSettings.ConfigDir
	originalConfigPath := settings.NginxSettings.ConfigPath
	settings.NginxSettings.ConfigDir = t.TempDir()
	settings.NginxSettings.ConfigPath = ""
	t.Cleanup(func() {
		model.Use(originalDB)
		query.Notification = originalNotification
		query.ExternalNotify = originalExternalNotify
		settings.CryptoSettings.Secret = originalSecret
		settings.NginxSettings.ConfigDir = originalConfigDir
		settings.NginxSettings.ConfigPath = originalConfigPath
	})

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Cert{}, &model.Notification{}, &model.ExternalNotify{},
		&model.AcmeUser{}, &model.DnsCredential{},
	))
	model.Use(db)
	testQuery := query.Use(db)
	query.Notification = &testQuery.Notification
	query.ExternalNotify = &testQuery.ExternalNotify
	return db
}

// writeAutoCertFile writes a self-signed certificate valid between notBefore
// and notAfter and returns its path.
func writeAutoCertFile(t *testing.T, notBefore, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "renew.example.com"},
		DNSNames:     []string{"renew.example.com"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	path := filepath.Join(settings.NginxSettings.ConfigDir, "cert.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return path
}

// dueCertificate inserts a local certificate whose file is close to expiry.
func dueCertificate(t *testing.T, db *gorm.DB, notBefore, notAfter time.Time) *model.Cert {
	t.Helper()
	path := writeAutoCertFile(t, notBefore, notAfter)
	cert := &model.Cert{
		Name:               "renew",
		Filename:           "renew.conf",
		Domains:            []string{"renew.example.com"},
		SSLCertificatePath: path,
		AutoCert:           model.AutoCertEnabled,
		ChallengeMethod:    model.CertChallengeMethodHTTP01,
		KeyType:            certcrypto.EC256,
		Status:             model.CertStatusSuccess,
	}
	require.NoError(t, db.Create(cert).Error)
	return cert
}

// withAutoRenewDispatch replaces the dispatch seam for one test.
func withAutoRenewDispatch(t *testing.T, fn func(ctx context.Context, certModel *model.Cert, options noderenewal.Options) (noderenewal.Result, error)) {
	t.Helper()
	original := autoRenewDispatch
	autoRenewDispatch = fn
	t.Cleanup(func() { autoRenewDispatch = original })
}

// withProbeStub replaces the post-failure HTTP-01 probe so tests never dial the
// network.
func withProbeStub(t *testing.T) {
	t.Helper()
	original := autoRenewHTTP01Probe
	autoRenewHTTP01Probe = func(context.Context, []string, ...HTTP01ProbeOption) ([]HTTP01ProbeResult, error) {
		return []HTTP01ProbeResult{{Domain: "renew.example.com", Status: HTTP01ProbeStatusFailure, Error: "stubbed"}}, nil
	}
	t.Cleanup(func() { autoRenewHTTP01Probe = original })
}

func TestAutoCertDispatchesLocalRenewal(t *testing.T) {
	db := newAutoCertTestDB(t)
	now := time.Now()
	cert := dueCertificate(t, db, now.Add(-89*24*time.Hour), now.Add(24*time.Hour))
	withProbeStub(t)

	var dispatched []*model.Cert
	withAutoRenewDispatch(t, func(_ context.Context, certModel *model.Cert, options noderenewal.Options) (noderenewal.Result, error) {
		dispatched = append(dispatched, certModel)
		require.True(t, options.Force, "the controller already decided the certificate is due")
		return noderenewal.Result{Renewed: true, NotAfter: now.Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)}, nil
	})

	autoCert(cert)
	require.Len(t, dispatched, 1)
	require.Equal(t, cert.ID, dispatched[0].ID)

	var stored model.Cert
	require.NoError(t, db.First(&stored, cert.ID).Error)
	require.Equal(t, model.CertStatusSuccess, stored.Status)
	require.Empty(t, stored.LastError)
	require.Empty(t, stored.LastAutoRenewError)
	require.NotNil(t, stored.LastAttemptAt)
	require.NotNil(t, stored.LastAutoRenewAt)
	require.Nil(t, stored.NextAutoRenewAt)

	var notification model.Notification
	require.NoError(t, db.Where("title = ?", "Renew Certificate Success").First(&notification).Error)
	require.Equal(t, model.NotificationSuccess, notification.Type)
}

func TestAutoCertDispatchesRemoteRenewal(t *testing.T) {
	db := newAutoCertTestDB(t)
	now := time.Now()
	cert := &model.Cert{
		Name:               "remote",
		Filename:           "remote.conf",
		Domains:            []string{"remote.example.com"},
		SSLCertificatePath: "/etc/nginx/ssl/remote.pem",
		AutoCert:           model.AutoCertEnabled,
		ChallengeMethod:    model.CertChallengeMethodHTTP01,
		KeyType:            certcrypto.EC256,
		IssueNodeID:        7,
		Status:             model.CertStatusSuccess,
	}
	require.NoError(t, db.Create(cert).Error)

	originalDependencies := autoRenewDependencies
	t.Cleanup(func() { autoRenewDependencies = originalDependencies })
	originalNodeRenewal := nodeRenewalDependencies
	t.Cleanup(func() { nodeRenewalDependencies = originalNodeRenewal })

	node := &model.Node{Model: model.Model{ID: 7}, Name: "remote", Kind: model.NodeKindRuntime, Enabled: true}
	var loaded []uint64
	autoRenewDependencies.loadNode = func(id uint64) (*model.Node, error) { loaded = append(loaded, id); return node, nil }
	autoRenewDependencies.newClient = func(*model.Node) (*agentclient.Client, error) { return nil, nil }
	leaf := testNodeCertificate(t, now.Add(-89*24*time.Hour), now.Add(24*time.Hour))
	autoRenewDependencies.certInfo = func(context.Context, *model.Node, *agentclient.Client, string) (*Info, *x509.Certificate, error) {
		return certificateInfo(leaf), leaf, nil
	}
	// The acme-node issuance path must never run from the renewal cron.
	nodeRenewalDependencies.issue = func(context.Context, *model.Node, *agentclient.Client, string, *ConfigPayload, *Logger) (*model.Cert, error) {
		t.Error("the renewal cron must not call the acme-node issuance path")
		return nil, nil
	}

	var dispatched bool
	withAutoRenewDispatch(t, func(_ context.Context, certModel *model.Cert, _ noderenewal.Options) (noderenewal.Result, error) {
		dispatched = true
		require.Equal(t, cert.ID, certModel.ID)
		return noderenewal.Result{Renewed: true}, nil
	})

	autoCert(cert)
	require.Equal(t, []uint64{7}, loaded)
	require.True(t, dispatched)

	var stored model.Cert
	require.NoError(t, db.First(&stored, cert.ID).Error)
	require.Equal(t, model.CertStatusSuccess, stored.Status)
	require.NotNil(t, stored.LastAttemptAt)
}

func TestAutoCertFailureRecordsStatusAndNotifies(t *testing.T) {
	db := newAutoCertTestDB(t)
	now := time.Now()
	cert := dueCertificate(t, db, now.Add(-89*24*time.Hour), now.Add(24*time.Hour))
	withProbeStub(t)

	withAutoRenewDispatch(t, func(context.Context, *model.Cert, noderenewal.Options) (noderenewal.Result, error) {
		return noderenewal.Result{}, errors.New(`module "cert-store-node" is not enabled`)
	})

	autoCert(cert)

	var stored model.Cert
	require.NoError(t, db.First(&stored, cert.ID).Error)
	require.Equal(t, model.CertStatusFailure, stored.Status)
	require.Contains(t, stored.LastError, "cert-store-node")
	require.Contains(t, stored.LastAutoRenewError, "cert-store-node")
	require.NotNil(t, stored.LastAttemptAt)
	require.NotNil(t, stored.LastAutoRenewAt)

	var notification model.Notification
	require.NoError(t, db.Where("title = ?", "Renew Certificate Error").First(&notification).Error)
	require.Equal(t, model.NotificationError, notification.Type)
}

func TestAutoCertSkipsCertificateThatIsNotDue(t *testing.T) {
	db := newAutoCertTestDB(t)
	now := time.Now()
	cert := dueCertificate(t, db, now.Add(-24*time.Hour), now.Add(89*24*time.Hour))

	called := false
	withAutoRenewDispatch(t, func(context.Context, *model.Cert, noderenewal.Options) (noderenewal.Result, error) {
		called = true
		return noderenewal.Result{Renewed: true}, nil
	})

	autoCert(cert)
	require.False(t, called, "a certificate far from expiry must not reach the node module")

	var stored model.Cert
	require.NoError(t, db.First(&stored, cert.ID).Error)
	require.Nil(t, stored.LastAutoRenewAt)
}

func TestAutoCertRetriesFailureRecordedByTheCron(t *testing.T) {
	db := newAutoCertTestDB(t)
	now := time.Now()
	cert := dueCertificate(t, db, now.Add(-89*24*time.Hour), now.Add(24*time.Hour))
	// A failure recorded by the cron is retried after the cooldown; the status
	// alone must not stop the retry.
	attempt := now.Add(-13 * time.Hour)
	cert.Status = model.CertStatusFailure
	cert.LastAutoRenewAt = &attempt
	cert.LastAutoRenewError = "previous renewal failed"
	require.NoError(t, db.Model(&model.Cert{}).Where("id = ?", cert.ID).
		Updates(map[string]any{"status": model.CertStatusFailure, "last_auto_renew_at": attempt, "last_auto_renew_error": "previous renewal failed"}).Error)
	withProbeStub(t)

	dispatched := false
	withAutoRenewDispatch(t, func(context.Context, *model.Cert, noderenewal.Options) (noderenewal.Result, error) {
		dispatched = true
		return noderenewal.Result{Renewed: true}, nil
	})

	autoCert(cert)
	require.True(t, dispatched)
}

func TestShouldSkipAutoCertByStatus(t *testing.T) {
	attempt := time.Now()
	cases := []struct {
		name string
		cert *model.Cert
		want bool
	}{
		{name: "pending is skipped", cert: &model.Cert{Status: model.CertStatusPending}, want: true},
		{name: "manual failure is skipped", cert: &model.Cert{Status: model.CertStatusFailure}, want: true},
		{name: "cron failure is retried", cert: &model.Cert{Status: model.CertStatusFailure, LastAutoRenewAt: &attempt}, want: false},
		{name: "success is processed", cert: &model.Cert{Status: model.CertStatusSuccess}, want: false},
		{name: "empty status is processed", cert: &model.Cert{}, want: false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.want, shouldSkipAutoCertByStatus(test.cert))
		})
	}
}
