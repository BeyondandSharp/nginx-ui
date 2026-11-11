package nodeseed

import (
	"context"
	"crypto/sha256"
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

func TestBuildFiltersCertificatesForNode(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	issued := &model.Cert{Name: "issued", Filename: "issued.conf", IssueNodeID: 7}
	synced := &model.Cert{Name: "synced", Filename: "synced.conf", SyncNodeIds: []uint64{7}}
	other := &model.Cert{Name: "other", Filename: "other.conf", SyncNodeIds: []uint64{9}}
	local := &model.Cert{Name: "local", Filename: "local.conf"}
	require.NoError(t, db.Create(issued).Error)
	require.NoError(t, db.Create(synced).Error)
	require.NoError(t, db.Create(other).Error)
	require.NoError(t, db.Create(local).Error)

	seed, err := Build(ctx, 7, Options{})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"certificates": 2}, seed.Counts())
	uids := []string{seed.Certificates[0].UID, seed.Certificates[1].UID}
	require.ElementsMatch(t, []string{
		archive.DeriveUID(archive.UIDKindCertificate, issued.ID),
		archive.DeriveUID(archive.UIDKindCertificate, synced.ID),
	}, uids)

	// The default payload must carry metadata only.
	raw, err := json.Marshal(seed.Params(NodeKey(7)))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private_key")
	require.NotContains(t, string(raw), "material")

	localSeed, err := BuildLocal(ctx, Options{})
	require.NoError(t, err)
	require.Len(t, localSeed.Certificates, 4, "the local node owns every record")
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
	require.Contains(t, record.Payload, "must_staple")
	require.Contains(t, record.Payload, "enable_common_name")
	require.Contains(t, record.Payload, "self_signed_config")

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

func TestBuildMaterialPolicy(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()
	const secret = "-----BEGIN PRIVATE KEY-----\nSUPER-SECRET-SEED\n-----END PRIVATE KEY-----\n"
	cert := &model.Cert{
		Name:        "material",
		Filename:    "material.conf",
		IssueNodeID: 7,
		Resource: &model.CertificateResource{
			Domain:            "material.example.com",
			PrivateKey:        []byte(secret),
			Certificate:       []byte("cert"),
			IssuerCertificate: []byte("issuer"),
			CSR:               []byte("csr"),
		},
	}
	require.NoError(t, db.Create(cert).Error)

	metadataSeed, err := Build(ctx, 7, Options{})
	require.NoError(t, err)
	require.Len(t, metadataSeed.Certificates, 1)
	require.Nil(t, metadataSeed.Certificates[0].Material)
	raw, err := json.Marshal(metadataSeed.Params(NodeKey(7)))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "SUPER-SECRET-SEED")

	// The model serializer decrypts the resource only for the explicit material
	// build.
	materialSeed, err := Build(ctx, 7, Options{WithMaterial: true})
	require.NoError(t, err)
	require.Len(t, materialSeed.Certificates, 1)
	material := materialSeed.Certificates[0].Material
	require.NotNil(t, material)
	require.Equal(t, secret, string(material.PrivateKey))
	require.Equal(t, "material.example.com", material.Domain)
	require.Equal(t, "issuer", string(material.IssuerCertificate))

	// Reading never writes the controller database.
	var stored model.Cert
	require.NoError(t, db.First(&stored, cert.ID).Error)
	require.NotNil(t, stored.Resource)
	require.Equal(t, secret, string(stored.Resource.PrivateKey))
}

// recordingRunner is a fake module runner for the seeder.
type recordingRunner struct {
	statusResult string
	seedErr      error
	actions      []string
	params       []map[string]any
}

func (r *recordingRunner) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	switch action {
	case ActionStatus:
		return []byte(r.statusResult), nil
	case ActionSeed:
		if r.seedErr != nil {
			return nil, r.seedErr
		}
		return []byte(`{"ok":true,"created":1}`), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

func TestEnsureNodeSeededSeedsOnce(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Cert{Name: "one", Filename: "one.conf", SyncNodeIds: []uint64{7}}).Error)

	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"certificates":0}}`}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)

	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
	require.Equal(t, "7", runner.params[1]["node_key"])
	certificates, ok := runner.params[1]["certificates"].([]certnode.SeedCertificate)
	require.True(t, ok)
	require.Len(t, certificates, 1)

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
	require.Len(t, certificates, 1, "the local node owns every record")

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
}
