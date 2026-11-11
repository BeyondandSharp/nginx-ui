package noderenewal

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/cert/dns"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newControllerDB opens a throwaway controller database and registers it as the
// process-wide model database. The tests in this package do not run in
// parallel because model.Use is process-wide.
func newControllerDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-noderenewal-test-secret"
	t.Cleanup(func() { settings.CryptoSettings.Secret = originalSecret })

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}, &model.AcmeUser{}, &model.DnsCredential{}))
	model.Use(db)
	t.Cleanup(func() { model.Use(nil) })
	return db
}

// createACMECredential inserts an ACME account with a real ECDSA key and
// returns it.
func createACMECredential(t *testing.T, db *gorm.DB) *model.AcmeUser {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	user := &model.AcmeUser{
		Name:  "test account",
		Email: "acme@example.com",
		CADir: "https://acme.example/directory",
		Proxy: "",
		Key:   model.PrivateKey{X: privateKey.PublicKey.X, Y: privateKey.PublicKey.Y, D: privateKey.D},
		Registration: model.AcmeRegistration{
			Body: acme.Account{Status: "valid", Contact: []string{"mailto:acme@example.com"}},
			URI:  "https://acme.example/account/1",
		},
	}
	require.NoError(t, db.Create(user).Error)
	return user
}

func TestBuildCapabilityHTTP01(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := &model.Cert{
		Filename:         "example.conf",
		ChallengeMethod:  model.CertChallengeMethodHTTP01,
		ACMEUserID:       user.ID,
		Profile:          "shortlived",
		MustStaple:       true,
		EnableCommonName: true,
		KeyType:          certcrypto.EC256,
	}
	require.NoError(t, db.Create(cert).Error)

	capability, err := BuildCapability(cert)
	require.NoError(t, err)
	require.Equal(t, "https://acme.example/directory", capability.CADir)
	require.Equal(t, "acme@example.com", capability.Email)
	require.Equal(t, "http01", capability.ChallengeMethod)
	require.Equal(t, "shortlived", capability.Profile)
	require.True(t, capability.MustStaple)
	require.True(t, capability.EnableCommonName)
	require.True(t, capability.Bundle)
	require.Equal(t, "EC256", capability.KeyType)
	require.Empty(t, capability.DNSProvider)
	require.Empty(t, capability.DNSEnv)
	require.NotEmpty(t, capability.HTTPPort, "the HTTP-01 port comes from the certificate settings")

	// The account key is a parseable PKCS#8 PEM block.
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(capability.AccountKeyPEM))
	require.NoError(t, err)
	require.NotNil(t, signer)

	// The registration uses the lego ExtendedAccount shape the engine parses.
	var registration map[string]any
	require.NoError(t, json.Unmarshal([]byte(capability.Registration), &registration))
	require.Equal(t, "https://acme.example/account/1", registration["accountURL"])
	require.Equal(t, "valid", registration["status"])

	// Building the capability never writes a row.
	var count int64
	require.NoError(t, db.Model(&model.Cert{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestBuildCapabilityDNS01(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	credential := &model.DnsCredential{
		Name:         "cloudflare",
		Provider:     "Cloudflare",
		ProviderCode: "cloudflare",
		Config: &dns.Config{Configuration: &dns.Configuration{
			Credentials: map[string]string{"CF_API_EMAIL": "user@example.com"},
			Additional:  map[string]string{"CF_API_KEY": "token"},
		}},
	}
	require.NoError(t, db.Create(credential).Error)
	cert := &model.Cert{
		Filename:        "dns.conf",
		ChallengeMethod: model.CertChallengeMethodDNS01,
		ACMEUserID:      user.ID,
		DnsCredentialID: credential.ID,
	}
	require.NoError(t, db.Create(cert).Error)

	capability, err := BuildCapability(cert)
	require.NoError(t, err)
	require.Equal(t, "cloudflare", capability.DNSProvider)
	require.Equal(t, map[string]string{
		"CF_API_EMAIL": "user@example.com",
		"CF_API_KEY":   "token",
	}, capability.DNSEnv)
}

func TestBuildCapabilityDNSWithoutCredentialFails(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := &model.Cert{
		Filename:        "dns.conf",
		ChallengeMethod: model.CertChallengeMethodDNS01,
		ACMEUserID:      user.ID,
	}
	require.NoError(t, db.Create(cert).Error)
	_, err := BuildCapability(cert)
	require.ErrorContains(t, err, "no DNS credential")
}

func TestBuildCapabilityResolvesDefaultAccount(t *testing.T) {
	db := newControllerDB(t)
	originalEmail, originalCADir := settings.CertSettings.Email, settings.CertSettings.CADir
	settings.CertSettings.Email = "default@example.com"
	settings.CertSettings.CADir = "https://acme.example/directory"
	t.Cleanup(func() {
		settings.CertSettings.Email = originalEmail
		settings.CertSettings.CADir = originalCADir
	})
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	defaultUser := &model.AcmeUser{
		Name:  "default",
		Email: "default@example.com",
		CADir: "https://acme.example/directory",
		Key:   model.PrivateKey{X: privateKey.PublicKey.X, Y: privateKey.PublicKey.Y, D: privateKey.D},
	}
	require.NoError(t, db.Create(defaultUser).Error)

	capability, err := BuildCapability(&model.Cert{Filename: "default.conf", ChallengeMethod: model.CertChallengeMethodHTTP01})
	require.NoError(t, err)
	require.Equal(t, "default@example.com", capability.Email)
}

func TestBuildCapabilityMissingAccountKeyFails(t *testing.T) {
	db := newControllerDB(t)
	user := &model.AcmeUser{Name: "empty", Email: "empty@example.com", CADir: "https://acme.example/directory"}
	require.NoError(t, db.Create(user).Error)
	_, err := BuildCapability(&model.Cert{ChallengeMethod: model.CertChallengeMethodHTTP01, ACMEUserID: user.ID})
	require.ErrorContains(t, err, "ACME account key is missing")
}

func TestBuildCapabilityUsesResourcePreferredChain(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := &model.Cert{
		ChallengeMethod: model.CertChallengeMethodHTTP01,
		ACMEUserID:      user.ID,
		Resource: &model.CertificateResource{
			Resource: &certificate.Resource{
				PreferredChain: "ISRG Root X1",
			},
		},
	}
	require.NoError(t, db.Create(cert).Error)
	capability, err := BuildCapability(cert)
	require.NoError(t, err)
	require.Equal(t, "ISRG Root X1", capability.PreferredChain)
}

// fakeRunner records the certificate node module actions of one dispatch.
type fakeRunner struct {
	getResult   string
	seedResult  string
	renewResult string
	renewErr    error
	// hasMaterial reports that a pre-existing record already carries material.
	hasMaterial bool
	// material tracks material seeded during this dispatch.
	material bool
	actions  []string
	params   []map[string]any
	nodes    []*model.Node
	clients  []*agentclient.Client
}

// seedHasMaterial reports whether a certs.seed payload carries material.
func seedHasMaterial(params map[string]any) bool {
	records, ok := params["certificates"].([]certnode.SeedCertificate)
	if !ok {
		return false
	}
	for _, record := range records {
		if record.Material != nil {
			return true
		}
	}
	return false
}

func (r *fakeRunner) Run(_ context.Context, node *model.Node, client *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	r.nodes = append(r.nodes, node)
	r.clients = append(r.clients, client)
	switch action {
	case nodeseed.ActionGet:
		if r.getResult == "" {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found"}`), nil
		}
		return []byte(r.getResult), nil
	case nodeseed.ActionSeed:
		if seedHasMaterial(params) {
			r.material = true
		}
		if r.seedResult == "" {
			return []byte(`{"ok":true,"created":1}`), nil
		}
		return []byte(r.seedResult), nil
	case nodeseed.ActionMaterialStatus:
		has := r.material || r.hasMaterial
		return []byte(`{"ok":true,"status":{"has_material":` + map[bool]string{true: "true", false: "false"}[has] + `}}`), nil
	case ActionRenewalRun:
		if r.renewErr != nil {
			return nil, r.renewErr
		}
		if r.renewResult == "" {
			return []byte(`{"ok":true,"uid":"` + archive.DeriveUID(archive.UIDKindCertificate, 1) + `","legacy_id":1,"renewed":true,"not_after":"2026-12-01T00:00:00Z"}`), nil
		}
		return []byte(r.renewResult), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

// testDependencies wires a fake runner and a no-op module activation.
func testDependencies(runner nodeseed.Runner) Dependencies {
	return Dependencies{
		Runner: runner,
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			return nil
		},
	}
}

func localCertificate(t *testing.T, db *gorm.DB, user *model.AcmeUser) *model.Cert {
	t.Helper()
	cert := &model.Cert{
		Name:            "local",
		Filename:        "local.conf",
		Domains:         []string{"local.example.com"},
		ChallengeMethod: model.CertChallengeMethodHTTP01,
		KeyType:         certcrypto.EC256,
		ACMEUserID:      user.ID,
		Resource: &model.CertificateResource{
			Domain:            "local.example.com",
			PrivateKey:        []byte("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n"),
			Certificate:       []byte("cert"),
			IssuerCertificate: []byte("issuer"),
		},
	}
	require.NoError(t, db.Create(cert).Error)
	return cert
}

func TestDispatcherRenewLocalNode(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)

	runner := &fakeRunner{}
	dispatcher := NewDispatcher(testDependencies(runner))
	result, err := dispatcher.Renew(context.Background(), cert, Options{Force: true, RenewBeforeDays: 30, Now: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)})
	require.NoError(t, err)
	require.True(t, result.Renewed)
	require.Equal(t, "2026-12-01T00:00:00Z", result.NotAfter)

	require.Equal(t, []string{nodeseed.ActionGet, nodeseed.ActionSeed, nodeseed.ActionMaterialStatus, ActionRenewalRun}, runner.actions)
	for _, node := range runner.nodes {
		require.Nil(t, node, "the local node dispatches without a node row")
	}
	// The local seed carries the material and the controller-derived sealing key.
	seedParams := runner.params[1]
	require.Equal(t, "0", seedParams["node_key"])
	require.NotEmpty(t, seedParams["sealer_key"])
	records := seedParams["certificates"].([]certnode.SeedCertificate)
	require.Len(t, records, 1)
	require.NotNil(t, records[0].Material)

	// The renewal action carries the scoped capability and the force decision.
	renewParams := runner.params[3]
	require.Equal(t, "0", renewParams["node_key"])
	require.EqualValues(t, cert.ID, renewParams["legacy_id"])
	require.Equal(t, archive.DeriveUID(archive.UIDKindCertificate, cert.ID), renewParams["uid"])
	require.Equal(t, "2026-03-04T05:06:07Z", renewParams["now"])
	require.NotEmpty(t, renewParams["sealer_key"])
	options := renewParams["options"].(map[string]any)
	require.Equal(t, true, options["force"])
	require.Equal(t, 30, options["renew_before_days"])
	capability := renewParams["capability"].(Capability)
	require.Equal(t, "acme@example.com", capability.Email)
	require.Equal(t, "https://acme.example/directory", capability.CADir)
	require.NotEmpty(t, capability.AccountKeyPEM)
	require.NotEmpty(t, capability.Registration)
}

func TestDispatcherRenewRemoteNode(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := &model.Cert{
		Name:            "remote",
		Filename:        "remote.conf",
		Domains:         []string{"remote.example.com"},
		ChallengeMethod: model.CertChallengeMethodHTTP01,
		KeyType:         certcrypto.EC256,
		ACMEUserID:      user.ID,
		IssueNodeID:     7,
		Resource: &model.CertificateResource{
			Domain:     "remote.example.com",
			PrivateKey: []byte("-----BEGIN PRIVATE KEY-----\nREMOTE-KEY\n-----END PRIVATE KEY-----\n"),
		},
	}
	require.NoError(t, db.Create(cert).Error)

	node := &model.Node{Model: model.Model{ID: 7}, Name: "remote", Kind: model.NodeKindRuntime, Enabled: true}
	var loaded []uint64
	runner := &fakeRunner{}
	deps := testDependencies(runner)
	deps.LoadNode = func(id uint64) (*model.Node, error) { loaded = append(loaded, id); return node, nil }
	deps.NewClient = func(*model.Node) (*agentclient.Client, error) { return nil, nil }
	dispatcher := NewDispatcher(deps)
	_, err := dispatcher.Renew(context.Background(), cert, Options{Force: true})
	require.NoError(t, err)
	require.Equal(t, []uint64{7}, loaded)
	require.Equal(t, []string{
		nodeseed.ActionGet,
		nodeseed.ActionSeed,
		nodeseed.ActionMaterialStatus,
		nodeseed.ActionSeed,
		nodeseed.ActionMaterialStatus,
		ActionRenewalRun,
	}, runner.actions)
	for _, item := range runner.nodes {
		require.Same(t, node, item)
	}

	// The first seed is metadata-only: the owner record is created without the
	// private key.
	seedParams := runner.params[1]
	require.Equal(t, "7", seedParams["node_key"])
	require.NotContains(t, seedParams, "sealer_key")
	records := seedParams["certificates"].([]certnode.SeedCertificate)
	require.Len(t, records, 1)
	require.Nil(t, records[0].Material)

	// D3 migration upgrades the owner record with the material and the
	// controller-derived sealing key, then verifies it persisted.
	materialSeed := runner.params[3]
	require.Equal(t, "7", materialSeed["node_key"])
	require.NotEmpty(t, materialSeed["sealer_key"])
	materialRecords := materialSeed["certificates"].([]certnode.SeedCertificate)
	require.Len(t, materialRecords, 1)
	require.NotNil(t, materialRecords[0].Material)
	require.Equal(t, "-----BEGIN PRIVATE KEY-----\nREMOTE-KEY\n-----END PRIVATE KEY-----\n", string(materialRecords[0].Material.PrivateKey))

	// The renewal carries the node sealing key so the module can open the
	// material it just received.
	renewParams := runner.params[5]
	require.Equal(t, "7", renewParams["node_key"])
	require.NotEmpty(t, renewParams["sealer_key"])
}

func TestDispatcherRenewSkipsSeedForExistingRecord(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)

	runner := &fakeRunner{getResult: `{"ok":true,"certificate":{"uid":"x"}}`, hasMaterial: true}
	dispatcher := NewDispatcher(testDependencies(runner))
	_, err := dispatcher.Renew(context.Background(), cert, Options{Force: true})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionGet, nodeseed.ActionMaterialStatus, ActionRenewalRun}, runner.actions)
}

func TestDispatcherRenewFailsWhenModuleCannotBeActivated(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)

	runner := &fakeRunner{}
	deps := testDependencies(runner)
	deps.EnsureModule = func(context.Context, *model.Node, *agentclient.Client, string) error {
		return errors.New(`module "cert-store-node" is not enabled`)
	}
	dispatcher := NewDispatcher(deps)
	_, err := dispatcher.Renew(context.Background(), cert, Options{Force: true})
	require.ErrorContains(t, err, "cert-store-node")
	require.ErrorContains(t, err, "not enabled")
	require.Empty(t, runner.actions, "no fallback action may run")
}

func TestDispatcherRenewFailsWhenModuleActionFails(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)

	runner := &fakeRunnerError{err: errors.New(`module "cert-store-node" is not enabled`)}
	dispatcher := NewDispatcher(testDependencies(runner))
	_, err := dispatcher.Renew(context.Background(), cert, Options{Force: true})
	require.ErrorContains(t, err, "not enabled")
	require.Equal(t, []string{nodeseed.ActionGet}, runner.actions, "no fallback action may run")
}

// fakeRunnerError fails every action, which models an absent or disabled
// certificate node module.
type fakeRunnerError struct {
	err     error
	actions []string
}

func (r *fakeRunnerError) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, action string, _ map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	return nil, r.err
}

func TestDispatcherRenewReportsNotRenewed(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)

	runner := &fakeRunner{renewResult: `{"ok":true,"renewed":false,"reason":"certificate is not due for renewal"}`}
	dispatcher := NewDispatcher(testDependencies(runner))
	_, err := dispatcher.Renew(context.Background(), cert, Options{})
	require.ErrorIs(t, err, ErrNotRenewed)
	require.ErrorContains(t, err, "certificate is not due for renewal")
}

func TestDispatcherRenewRejectsDisabledOwningNode(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)
	cert.IssueNodeID = 7

	runner := &fakeRunner{}
	deps := testDependencies(runner)
	deps.LoadNode = func(uint64) (*model.Node, error) { return &model.Node{Enabled: false}, nil }
	dispatcher := NewDispatcher(deps)
	_, err := dispatcher.Renew(context.Background(), cert, Options{})
	require.ErrorContains(t, err, "disabled")
	require.Empty(t, runner.actions)
}

func TestDispatcherRenewRejectsMissingOwningNode(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	cert := localCertificate(t, db, user)
	cert.IssueNodeID = 7

	deps := testDependencies(&fakeRunner{})
	deps.LoadNode = func(uint64) (*model.Node, error) { return nil, errors.New("node is gone") }
	dispatcher := NewDispatcher(deps)
	_, err := dispatcher.Renew(context.Background(), cert, Options{})
	require.ErrorContains(t, err, "node is gone")
}
