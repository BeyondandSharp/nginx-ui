package nodeseed

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newControllerDB opens a throwaway controller database, registers it as the
// process-wide model database and returns it. The tests in this package do not
// run in parallel because model.Use is process-wide.
func newControllerDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-nodeseed-test-secret"
	t.Cleanup(func() { settings.CryptoSettings.Secret = originalSecret })

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	model.Use(db)
	t.Cleanup(func() { model.Use(nil) })
	return db
}

// runtimeNode returns a runtime node with the given id.
func runtimeNode(id uint64) *model.Node {
	return &model.Node{
		Model: model.Model{ID: id},
		Name:  "node",
		Kind:  model.NodeKindRuntime,
	}
}

// writeFile writes content and returns its path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// digest returns the lower-case hex SHA-256 of content.
func digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestOwningNodeID(t *testing.T) {
	require.EqualValues(t, 0, OwningNodeID(nil))
	require.EqualValues(t, 0, OwningNodeID(&model.Cert{}))
	require.EqualValues(t, 7, OwningNodeID(&model.Cert{IssueNodeID: 7}))
	// A sync target does not own the record.
	require.EqualValues(t, 0, OwningNodeID(&model.Cert{SyncNodeIds: []uint64{9}}))
}

func TestBuildSeedsOnlyTheOwningNode(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	issued := &model.Cert{Name: "issued", Filename: "issued.conf", IssueNodeID: 7}
	other := &model.Cert{Name: "other", Filename: "other.conf", IssueNodeID: 9}
	synced := &model.Cert{Name: "synced", Filename: "synced.conf", SyncNodeIds: []uint64{7}}
	local := &model.Cert{Name: "local", Filename: "local.conf"}
	for _, cert := range []*model.Cert{issued, other, synced, local} {
		require.NoError(t, db.Create(cert).Error)
	}

	seed, err := Build(ctx, 7, Options{})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"certificates": 1}, seed.Counts())
	require.Equal(t, archive.DeriveUID(archive.UIDKindCertificate, issued.ID), seed.Certificates[0].UID)

	// A record that is merely copied to the node is owned by the node that
	// issued it, so it is not part of the seed of its sync target.
	require.NotEqual(t, archive.DeriveUID(archive.UIDKindCertificate, synced.ID), seed.Certificates[0].UID)
}

func TestBuildLocalOwnsRecordsWithoutIssueNode(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	issued := &model.Cert{Name: "issued", Filename: "issued.conf", IssueNodeID: 7}
	synced := &model.Cert{Name: "synced", Filename: "synced.conf", SyncNodeIds: []uint64{7}}
	local := &model.Cert{Name: "local", Filename: "local.conf"}
	for _, cert := range []*model.Cert{issued, synced, local} {
		require.NoError(t, db.Create(cert).Error)
	}

	seed, err := BuildLocal(ctx, Options{})
	require.NoError(t, err)
	require.Len(t, seed.Certificates, 2, "the local node owns every record without an issue node")
	uids := []string{seed.Certificates[0].UID, seed.Certificates[1].UID}
	require.ElementsMatch(t, []string{
		archive.DeriveUID(archive.UIDKindCertificate, synced.ID),
		archive.DeriveUID(archive.UIDKindCertificate, local.ID),
	}, uids)
	require.Equal(t, LocalNodeKey, NodeKey(0))
}

func TestBuildRecordsFileFingerprintsAndPayload(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	certificateContent := "-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----\n"
	keyContent := "-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n"
	certificatePath := writeFile(t, "cert.pem", certificateContent)
	keyPath := writeFile(t, "key.pem", keyContent)
	missingPath := filepath.Join(t.TempDir(), "missing.pem")
	cert := &model.Cert{
		Name:                  "files",
		Filename:              "files.conf",
		SSLCertificatePath:    certificatePath,
		SSLCertificateKeyPath: keyPath,
		IssueNodeID:           7,
		MustStaple:            true,
		EnableCommonName:      true,
		SelfSignedConfig:      &model.SelfSignedCertConfig{ValidityDays: 30},
	}
	require.NoError(t, db.Create(cert).Error)

	seed, err := Build(ctx, 7, Options{})
	require.NoError(t, err)
	require.Len(t, seed.Certificates, 1)
	record := seed.Certificates[0]
	require.Len(t, record.Files, 2)
	byKind := make(map[string]certnode.SeedFile, len(record.Files))
	for _, file := range record.Files {
		byKind[file.Kind] = file
	}
	require.Equal(t, digest(certificateContent), byKind[certshard.FileKindCertificate].SHA256)
	require.EqualValues(t, len(certificateContent), byKind[certshard.FileKindCertificate].Size)
	require.Equal(t, digest(keyContent), byKind[certshard.FileKindPrivateKey].SHA256)

	require.NotNil(t, record.Payload)
	require.Contains(t, record.Payload, "legacy_id")
	require.Contains(t, record.Payload, "must_staple")
	require.Contains(t, record.Payload, "enable_common_name")
	require.Contains(t, record.Payload, "self_signed_config")
	var legacyID uint64
	require.NoError(t, json.Unmarshal(record.Payload["legacy_id"], &legacyID))
	require.Equal(t, cert.ID, legacyID)

	// An unreadable path stays recorded without a digest.
	unreadable := &model.Cert{Name: "missing", Filename: "missing.conf", SSLCertificatePath: missingPath, IssueNodeID: 7}
	require.NoError(t, db.Create(unreadable).Error)
	seed, err = Build(ctx, 7, Options{})
	require.NoError(t, err)
	var found bool
	for _, item := range seed.Certificates {
		if item.Filename != "missing.conf" {
			continue
		}
		found = true
		require.Len(t, item.Files, 1)
		require.Empty(t, item.Files[0].SHA256)
		require.Zero(t, item.Files[0].Size)
	}
	require.True(t, found)
}

func TestBuildRecordCarriesACMEResourceIdentifiers(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	cert := &model.Cert{
		Name:        "resource",
		Filename:    "resource.conf",
		IssueNodeID: 7,
		Resource: &model.CertificateResource{
			Resource: &certificate.Resource{
				ID:             "resource-id",
				CertURL:        "https://acme.example/cert/1",
				CertStableURL:  "https://acme.example/cert/1/stable",
				PreferredChain: "ISRG Root X1",
			},
			Domain: "resource.example.com",
		},
	}
	require.NoError(t, db.Create(cert).Error)

	seed, err := BuildRecord(ctx, cert.ID, Options{})
	require.NoError(t, err)
	require.Len(t, seed.Certificates, 1)
	record := seed.Certificates[0]
	require.Nil(t, record.Material, "a remote owning node receives metadata only")

	var value string
	require.NoError(t, json.Unmarshal(record.Payload["domain"], &value))
	require.Equal(t, "resource.example.com", value)
	require.NoError(t, json.Unmarshal(record.Payload["acme_resource_id"], &value))
	require.Equal(t, "resource-id", value)
	require.NoError(t, json.Unmarshal(record.Payload["cert_url"], &value))
	require.Equal(t, "https://acme.example/cert/1", value)
	require.NoError(t, json.Unmarshal(record.Payload["cert_stable_url"], &value))
	require.Equal(t, "https://acme.example/cert/1/stable", value)
	require.NoError(t, json.Unmarshal(record.Payload["preferred_chain"], &value))
	require.Equal(t, "ISRG Root X1", value)
}

func TestBuildMaterialPolicy(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()
	const secret = "-----BEGIN PRIVATE KEY-----\nSUPER-SECRET-SEED\n-----END PRIVATE KEY-----\n"
	resource := &model.CertificateResource{
		Domain:            "material.example.com",
		PrivateKey:        []byte(secret),
		Certificate:       []byte("cert"),
		IssuerCertificate: []byte("issuer"),
		CSR:               []byte("csr"),
	}
	remote := &model.Cert{Name: "remote", Filename: "remote.conf", IssueNodeID: 7, Resource: resource}
	local := &model.Cert{Name: "local", Filename: "local.conf", Resource: resource}
	require.NoError(t, db.Create(remote).Error)
	require.NoError(t, db.Create(local).Error)

	// A runtime owning node receives metadata only, even when material is
	// requested: the key never leaves the controller for a remote host.
	metadataSeed, err := Build(ctx, 7, Options{})
	require.NoError(t, err)
	require.Len(t, metadataSeed.Certificates, 1)
	require.Nil(t, metadataSeed.Certificates[0].Material)
	raw, err := json.Marshal(metadataSeed.Params(NodeKey(7)))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "SUPER-SECRET-SEED")

	remoteMaterial, err := Build(ctx, 7, Options{WithMaterial: true})
	require.NoError(t, err)
	require.Len(t, remoteMaterial.Certificates, 1)
	require.Nil(t, remoteMaterial.Certificates[0].Material)

	// An explicit caller may lift the local-only rule for a migration.
	explicit, err := Build(ctx, 7, Options{WithMaterial: true, AllowNonLocalMaterial: true})
	require.NoError(t, err)
	require.NotNil(t, explicit.Certificates[0].Material)
	require.Equal(t, secret, string(explicit.Certificates[0].Material.PrivateKey))

	// The local node owns the record of the local certificate and may receive
	// the material.
	localSeed, err := BuildLocal(ctx, Options{WithMaterial: true})
	require.NoError(t, err)
	require.Len(t, localSeed.Certificates, 1)
	material := localSeed.Certificates[0].Material
	require.NotNil(t, material)
	require.Equal(t, secret, string(material.PrivateKey))
	require.Equal(t, "material.example.com", material.Domain)

	// Reading never writes the controller database.
	var stored model.Cert
	require.NoError(t, db.First(&stored, local.ID).Error)
	require.NotNil(t, stored.Resource)
	require.Equal(t, secret, string(stored.Resource.PrivateKey))
}

func TestSealerKeyIsDeterministicPerNode(t *testing.T) {
	original := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "controller-secret"
	t.Cleanup(func() { settings.CryptoSettings.Secret = original })

	first, err := SealerKey(LocalNodeKey)
	require.NoError(t, err)
	second, err := SealerKey(LocalNodeKey)
	require.NoError(t, err)
	require.Equal(t, first, second)

	remote, err := SealerKey("7")
	require.NoError(t, err)
	require.NotEqual(t, first, remote)

	decoded, err := base64.StdEncoding.DecodeString(first)
	require.NoError(t, err)
	require.Len(t, decoded, 32)

	settings.CryptoSettings.Secret = ""
	_, err = SealerKey(LocalNodeKey)
	require.ErrorIs(t, err, ErrSealerKeyUnavailable)
}

// recordingRunner is a fake module runner for the seeder.
type recordingRunner struct {
	statusResult        string
	getResult           string
	seedErr             error
	material            bool
	materialFingerprint string
	actions             []string
	params              []map[string]any
}

// seedPayloadHasMaterial reports whether a certs.seed payload carries material.
func seedPayloadHasMaterial(params map[string]any) bool {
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

func (r *recordingRunner) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	switch action {
	case ActionStatus:
		return []byte(r.statusResult), nil
	case ActionGet:
		if r.getResult == "" {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found"}`), nil
		}
		return []byte(r.getResult), nil
	case ActionSeed:
		if r.seedErr != nil {
			return nil, r.seedErr
		}
		if seedPayloadHasMaterial(params) {
			r.material = true
		}
		return []byte(`{"ok":true,"created":1}`), nil
	case ActionMaterialStatus:
		fingerprint := r.materialFingerprint
		return []byte(`{"ok":true,"status":{"has_material":` + map[bool]string{true: "true", false: "false"}[r.material] + `,"fingerprint":"` + fingerprint + `"}}`), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

func TestEnsureCertificateOnOwningNodeSeedsMissingRecord(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Cert{
		Name: "local", Filename: "local.conf",
		Resource: &model.CertificateResource{
			Domain:     "local.example.com",
			PrivateKey: []byte("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n"),
		},
	}).Error)
	var cert model.Cert
	require.NoError(t, db.First(&cert).Error)

	runner := &recordingRunner{}
	ensurer := NewEnsurer(runner)
	require.NoError(t, ensurer.EnsureCertificateOnOwningNode(context.Background(), nil, nil, &cert, Options{WithMaterial: true}))

	require.Equal(t, []string{ActionGet, ActionSeed}, runner.actions)
	require.Equal(t, LocalNodeKey, runner.params[0]["node_key"])
	require.Equal(t, CertificateUID(cert.ID), runner.params[0]["uid"])

	seedParams := runner.params[1]
	require.Equal(t, LocalNodeKey, seedParams["node_key"])
	sealerKey, ok := seedParams["sealer_key"].(string)
	require.True(t, ok, "the local seed must carry the controller-derived sealing key")
	require.NotEmpty(t, sealerKey)
	records, ok := seedParams["certificates"].([]certnode.SeedCertificate)
	require.True(t, ok)
	require.Len(t, records, 1)
}

func TestEnsureCertificateOnOwningNodeSkipsExistingRecord(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Cert{Name: "local", Filename: "local.conf"}).Error)
	var cert model.Cert
	require.NoError(t, db.First(&cert).Error)

	runner := &recordingRunner{getResult: `{"ok":true,"certificate":{"uid":"x"}}`}
	ensurer := NewEnsurer(runner)
	require.NoError(t, ensurer.EnsureCertificateOnOwningNode(context.Background(), nil, nil, &cert, Options{WithMaterial: true}))
	require.Equal(t, []string{ActionGet}, runner.actions)
}

func TestEnsureCertificateOnOwningNodeFailsOnModuleError(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Cert{Name: "local", Filename: "local.conf"}).Error)
	var cert model.Cert
	require.NoError(t, db.First(&cert).Error)

	runner := &recordingRunner{getResult: `{"ok":false,"error":"node database is unavailable"}`}
	ensurer := NewEnsurer(runner)
	err := ensurer.EnsureCertificateOnOwningNode(context.Background(), nil, nil, &cert, Options{})
	require.ErrorContains(t, err, "node database is unavailable")
	require.Equal(t, []string{ActionGet}, runner.actions)
}

func TestSeedParamsRefusesMaterialForRuntimeNode(t *testing.T) {
	seed := &Seed{Certificates: []certnode.SeedCertificate{{
		UID:      CertificateUID(1),
		Material: &certnode.SeedMaterial{PrivateKey: []byte("key")},
	}}}
	_, err := seedParams(seed, "7", false)
	require.ErrorContains(t, err, "refusing to seed certificate material")
	require.True(t, seed.HasMaterial())
}

func TestEnsureNodeSeededSeedsOnce(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Cert{Name: "one", Filename: "one.conf", IssueNodeID: 7}).Error)

	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"certificates":0}}`}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)

	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
	require.Equal(t, "7", runner.params[1]["node_key"])
	certificates, ok := runner.params[1]["certificates"].([]certnode.SeedCertificate)
	require.True(t, ok)
	require.Len(t, certificates, 1)
	_, hasSealerKey := runner.params[1]["sealer_key"]
	require.False(t, hasSealerKey, "a runtime node must not receive the controller sealing key")

	// The second call reuses the in-process marker.
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
}

func TestEnsureNodeSeededSkipsPopulatedNode(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"certificates":3}}`}
	ensurer := NewEnsurer(runner)
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), runtimeNode(7), nil))
	require.Equal(t, []string{ActionStatus}, runner.actions)
}

func TestEnsureNodeSeededRetriesAfterFailure(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{}}`,
		seedErr:      errors.New("agent unavailable"),
	}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)
	require.ErrorContains(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil), "agent unavailable")
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)

	runner.seedErr = nil
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed, ActionStatus, ActionSeed}, runner.actions)
}

func TestEnsureNodeSeededIgnoresNonRuntimeNode(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{}}`}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)
	node.Kind = model.NodeKindFull
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), nil, nil))
	require.Empty(t, runner.actions)
}

func TestEnsureLocalSeededSeedsNodeKeyZeroOnce(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Cert{Name: "local", Filename: "local.conf", SyncNodeIds: []uint64{9}}).Error)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"certificates":0}}`}
	ensurer := NewEnsurer(runner)

	require.NoError(t, ensurer.EnsureLocalSeeded(context.Background()))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
	require.Equal(t, LocalNodeKey, runner.params[1]["node_key"])
	certificates := runner.params[1]["certificates"].([]certnode.SeedCertificate)
	require.Len(t, certificates, 1, "the local node owns every record without an issue node")

	require.NoError(t, ensurer.EnsureLocalSeeded(context.Background()))
	require.Len(t, runner.actions, 2)
}

func TestNodeHasCertificatesAcceptsStatusShapes(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "nested empty", raw: `{"counts":{}}`, want: false},
		{name: "nested populated", raw: `{"counts":{"certificates":1}}`, want: true},
		{name: "flat populated", raw: `{"certificates":2}`, want: true},
		{name: "flat empty", raw: `{"certificates":0}`, want: false},
		{name: "unrelated numbers ignored", raw: `{"schema_version":2}`, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := nodeHasCertificates([]byte(test.raw))
			require.NoError(t, err)
			require.Equal(t, test.want, got)
		})
	}
	_, err := nodeHasCertificates([]byte(`{"ok":false,"error":"db unavailable"}`))
	require.ErrorContains(t, err, "db unavailable")
}

func TestModuleActionError(t *testing.T) {
	require.NoError(t, ModuleActionError([]byte(`{"ok":true}`)))
	require.Error(t, ModuleActionError([]byte(`{"ok":false}`)))
	require.NoError(t, ModuleActionError([]byte(`not json`)))
	require.ErrorContains(t, ModuleActionError([]byte(`{"ok":false,"message":"boom"}`)), "boom")
	require.True(t, IsRecordNotFound(errors.New("certshard: certificate record not found: uid")))
	require.False(t, IsRecordNotFound(errors.New("node database is unavailable")))
}

func TestSeedParamsAllowsOwnerMaterialMigration(t *testing.T) {
	_ = newControllerDB(t) // sets the crypto secret the sealing key derives from
	seed := &Seed{Certificates: []certnode.SeedCertificate{{
		UID:      CertificateUID(1),
		Material: &certnode.SeedMaterial{PrivateKey: []byte("key")},
	}}}
	params, err := seedParams(seed, "7", true)
	require.NoError(t, err)
	require.Equal(t, "7", params["node_key"])
	require.NotEmpty(t, params["sealer_key"])
	records, ok := params["certificates"].([]certnode.SeedCertificate)
	require.True(t, ok)
	require.NotNil(t, records[0].Material)
}

func TestEnsureCertificateMaterialMigratesOwnerRecord(t *testing.T) {
	db := newControllerDB(t)
	cert := &model.Cert{
		Name: "remote", Filename: "remote.conf", IssueNodeID: 7, Fingerprint: "AA:BB",
		Resource: &model.CertificateResource{
			Domain:     "remote.example.com",
			PrivateKey: []byte("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n"),
		},
	}
	require.NoError(t, db.Create(cert).Error)

	runner := &recordingRunner{materialFingerprint: "AA:BB"}
	ensurer := NewEnsurer(runner)
	migrated, err := ensurer.EnsureCertificateMaterial(context.Background(), nil, nil, cert)
	require.NoError(t, err)
	require.True(t, migrated)

	require.Equal(t, []string{ActionMaterialStatus, ActionSeed, ActionMaterialStatus}, runner.actions)
	seedParams := runner.params[1]
	require.Equal(t, "7", seedParams["node_key"])
	require.NotEmpty(t, seedParams["sealer_key"])
	records := seedParams["certificates"].([]certnode.SeedCertificate)
	require.Len(t, records, 1)
	require.NotNil(t, records[0].Material)
}

func TestEnsureCertificateMaterialSkipsExistingMaterial(t *testing.T) {
	db := newControllerDB(t)
	cert := &model.Cert{Name: "remote", Filename: "remote.conf", IssueNodeID: 7, Fingerprint: "AA:BB"}
	require.NoError(t, db.Create(cert).Error)

	runner := &recordingRunner{material: true, materialFingerprint: "AA:BB"}
	ensurer := NewEnsurer(runner)
	migrated, err := ensurer.EnsureCertificateMaterial(context.Background(), nil, nil, cert)
	require.NoError(t, err)
	require.False(t, migrated)
	require.Equal(t, []string{ActionMaterialStatus}, runner.actions)
}

func TestEnsureCertificateMaterialRequiresControllerMaterial(t *testing.T) {
	db := newControllerDB(t)
	cert := &model.Cert{Name: "remote", Filename: "remote.conf", IssueNodeID: 7}
	require.NoError(t, db.Create(cert).Error)

	runner := &recordingRunner{}
	ensurer := NewEnsurer(runner)
	_, err := ensurer.EnsureCertificateMaterial(context.Background(), nil, nil, cert)
	require.ErrorContains(t, err, "no controller material")
	require.Equal(t, []string{ActionMaterialStatus}, runner.actions)
}

func TestHasMaterialProbesWithoutSeeding(t *testing.T) {
	db := newControllerDB(t)
	cert := &model.Cert{
		Name: "remote", Filename: "remote.conf", IssueNodeID: 7,
		Resource: &model.CertificateResource{
			Domain:     "remote.example.com",
			PrivateKey: []byte("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n"),
		},
	}
	require.NoError(t, db.Create(cert).Error)

	runner := &recordingRunner{}
	ensurer := NewEnsurer(runner)
	hasMaterial, err := ensurer.HasMaterial(context.Background(), nil, nil, cert)
	require.NoError(t, err)
	require.False(t, hasMaterial)
	require.Equal(t, []string{ActionMaterialStatus}, runner.actions, "the probe must not seed")
	require.Equal(t, "7", runner.params[0]["node_key"])
	require.Equal(t, CertificateUID(cert.ID), runner.params[0]["uid"])

	runner.material = true
	hasMaterial, err = ensurer.HasMaterial(context.Background(), nil, nil, cert)
	require.NoError(t, err)
	require.True(t, hasMaterial)

	_, err = ensurer.HasMaterial(context.Background(), nil, nil, nil)
	require.ErrorContains(t, err, "certificate is nil")
}

func TestEnsureCertificateMaterialRejectsFingerprintMismatch(t *testing.T) {
	db := newControllerDB(t)
	cert := &model.Cert{
		Name: "remote", Filename: "remote.conf", IssueNodeID: 7, Fingerprint: "AA:BB",
		Resource: &model.CertificateResource{Domain: "remote.example.com", PrivateKey: []byte("KEY")},
	}
	require.NoError(t, db.Create(cert).Error)

	runner := &recordingRunner{materialFingerprint: "ZZ:ZZ"}
	ensurer := NewEnsurer(runner)
	_, err := ensurer.EnsureCertificateMaterial(context.Background(), nil, nil, cert)
	require.ErrorContains(t, err, "fingerprint mismatch")
}
