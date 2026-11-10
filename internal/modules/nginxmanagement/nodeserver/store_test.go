package nodeserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// decodeSeed mimics the module protocol decoding of a db.seed payload.
func decodeSeed(t *testing.T, raw map[string]any) SeedPayload {
	t.Helper()
	encoded, err := json.Marshal(raw)
	require.NoError(t, err)
	var payload SeedPayload
	require.NoError(t, json.Unmarshal(encoded, &payload))
	return payload
}

func TestNormalizeNodeKey(t *testing.T) {
	cases := []struct {
		name    string
		raw     any
		want    string
		wantErr bool
	}{
		{name: "nil defaults to zero", raw: nil, want: "0"},
		{name: "empty string defaults to zero", raw: "", want: "0"},
		{name: "decimal string", raw: "7", want: "7"},
		{name: "leading zeros", raw: "007", want: "7"},
		{name: "json number", raw: json.Number("12"), want: "12"},
		{name: "float64 integer", raw: float64(42), want: "42"},
		{name: "int", raw: 9, want: "9"},
		{name: "uint64", raw: uint64(11), want: "11"},
		{name: "negative", raw: -1, wantErr: true},
		{name: "fraction", raw: 1.5, wantErr: true},
		{name: "path traversal", raw: "../7", wantErr: true},
		{name: "separator", raw: "7/8", wantErr: true},
		{name: "letters", raw: "seven", wantErr: true},
		{name: "bool", raw: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeNodeKey(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
				require.ErrorIs(t, err, ErrInvalidNodeKey)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestNodeKeyFromParamsEnv(t *testing.T) {
	params := map[string]any{"node_key": "7"}
	key, err := NodeKeyFromParamsEnv(params, func(string) string { return "9" })
	require.NoError(t, err)
	require.Equal(t, "7", key)

	key, err = NodeKeyFromParamsEnv(map[string]any{}, func(name string) string {
		if name == EnvNodeKey {
			return "9"
		}
		return ""
	})
	require.NoError(t, err)
	require.Equal(t, "9", key)

	key, err = NodeKeyFromParamsEnv(nil, nil)
	require.NoError(t, err)
	require.Equal(t, DefaultNodeKey, key)
}

func TestOpenCreatesNodeDatabaseWithPermissions(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	require.Equal(t, filepath.Join(fixture.dbRoot, "7", DatabaseFileName), store.Path())
	require.Equal(t, "7", store.NodeKey())

	dirInfo, err := os.Stat(filepath.Dir(store.Path()))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	fileInfo, err := os.Stat(store.Path())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())

	var journalMode string
	require.NoError(t, store.DB().Raw("PRAGMA journal_mode").Scan(&journalMode).Error)
	require.Equal(t, "wal", strings.ToLower(journalMode))

	storedKey, found, err := readMeta(store.DB(), metaKeyNodeKey)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "7", storedKey)
	storedSchema, found, err := readMeta(store.DB(), metaKeySchema)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, SchemaVersion, storedSchema)

	// The node-owned tables exist; controller-only tables do not.
	var tables []struct{ Name string }
	require.NoError(t, store.DB().Raw("SELECT name FROM sqlite_master WHERE type = 'table'").Scan(&tables).Error)
	names := make(map[string]bool, len(tables))
	for _, table := range tables {
		names[table.Name] = true
	}
	for _, expected := range []string{
		"namespaces", "sites", "streams", "access_lists", "upstream_configs",
		"site_configs", "certs", "configs", "config_backups", nodeMetaTableName,
	} {
		require.True(t, names[expected], "missing table %s", expected)
	}
	for _, forbidden := range []string{"users", "nodes", "llm_sessions", "dns_credentials", "acme_users"} {
		require.False(t, names[forbidden], "controller-only table %s must not exist", forbidden)
	}

	status, err := store.Status(context.Background())
	require.NoError(t, err)
	require.True(t, status.OK)
	require.Equal(t, "7", status.NodeKey)
	require.Equal(t, SchemaVersion, status.SchemaVersion)
	require.Equal(t, "-rw-------", status.Mode)
	for _, name := range []string{"sites", "streams", "access_lists", "upstream_configs", "certificates"} {
		require.Zero(t, status.Counts[name], "count %s", name)
	}
}

func TestOpenRejectsAnotherNodeKey(t *testing.T) {
	fixture := newNodeFixture(t)
	first, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	require.NoError(t, first.Close())

	// The node key is part of the path, so a mismatch can only happen when a
	// database is moved or restored under another key directory.
	require.NoError(t, os.Rename(filepath.Join(fixture.dbRoot, "7"), filepath.Join(fixture.dbRoot, "8")))

	_, err = Open(fixture.storeConfig("8"))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNodeKeyMismatch)

	// The original node still opens and is unchanged.
	require.NoError(t, os.Rename(filepath.Join(fixture.dbRoot, "8"), filepath.Join(fixture.dbRoot, "7")))
	reopened, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	require.NoError(t, reopened.Close())
}

func TestOpenRejectsUnownedDatabase(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("0"))
	require.NoError(t, err)
	_, err = store.Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)
	require.NoError(t, store.DB().Exec("DELETE FROM "+nodeMetaTableName).Error)
	require.NoError(t, store.Close())

	_, err = Open(fixture.storeConfig("0"))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrUnownedDatabase)
}

func TestSeedIsIdempotentAndFiltersCertificateMaterial(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	payload := decodeSeed(t, seedPayload())
	first, err := store.Seed(context.Background(), payload)
	require.NoError(t, err)
	require.True(t, first.OK)
	require.Equal(t, 6, first.Created)
	require.Zero(t, first.Updated)
	for kind, counts := range first.Counts {
		require.Equal(t, 1, counts.Created, "created %s", kind)
	}

	second, err := store.Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)
	require.Zero(t, second.Created)
	require.Zero(t, second.Updated)
	require.Equal(t, 6, second.Skipped)

	// The namespace snapshot keeps the controller id the seeded site
	// references.
	var namespace model.Namespace
	require.NoError(t, store.DB().First(&namespace).Error)
	require.Equal(t, uint64(5), namespace.ID)
	require.Equal(t, "production", namespace.Name)

	var site model.Site
	require.NoError(t, store.DB().Where("path = ?", "example.com").First(&site).Error)
	require.Equal(t, uint64(5), site.NamespaceID)
	require.Equal(t, "seeded site", site.Description)

	var accessList model.AccessList
	require.NoError(t, store.DB().Where("slug = ?", "node-acl").First(&accessList).Error)
	require.Len(t, accessList.Rules, 1)
	require.Equal(t, "10.0.0.0/8", accessList.Rules[0].Value)

	var certificate model.Cert
	require.NoError(t, store.DB().Where("filename = ?", "example.com").First(&certificate).Error)
	require.Equal(t, []string{"example.com"}, certificate.Domains)
	require.Equal(t, "RSA2048", string(certificate.KeyType))
	require.Nil(t, certificate.Resource, "db.seed must never store certificate material")

	// The marker material from the seed payload appears in no database file,
	// including the WAL and shared-memory side files.
	entries, err := os.ReadDir(filepath.Dir(store.Path()))
	require.NoError(t, err)
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(filepath.Dir(store.Path()), entry.Name()))
		require.NoError(t, err)
		require.NotContains(t, string(content), "node-secret-marker", "file %s", entry.Name())
	}
}

func TestSeedUpdatesChangedRecords(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	_, err = store.Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)

	changed := seedPayload()
	changed["sites"] = []map[string]any{{
		"path":          "example.com",
		"description":   "updated site",
		"namespace_id":  5,
		"sync_node_ids": []uint64{7},
	}}
	changed["certificates"] = []map[string]any{{
		"name":     "example.com",
		"filename": "example.com",
		"domains":  []string{"example.com", "www.example.com"},
		"status":   "failure",
	}}
	result, err := store.Seed(context.Background(), decodeSeed(t, changed))
	require.NoError(t, err)
	require.Equal(t, 1, result.Counts["sites"].Updated)
	require.Equal(t, 1, result.Counts["certificates"].Updated)

	var site model.Site
	require.NoError(t, store.DB().Where("path = ?", "example.com").First(&site).Error)
	require.Equal(t, "updated site", site.Description)

	var certificate model.Cert
	require.NoError(t, store.DB().Where("filename = ?", "example.com").First(&certificate).Error)
	require.Equal(t, []string{"example.com", "www.example.com"}, certificate.Domains)
	require.Equal(t, "failure", certificate.Status)
}

func TestSeedRecordsSurviveReopen(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	_, err = store.Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)
	require.NoError(t, store.Close())

	reopened, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	status, err := reopened.Status(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, status.Counts["sites"])
	require.EqualValues(t, 1, status.Counts["certificates"])
}

func TestResetRemovesRecords(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	_, err = store.Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)

	result, err := store.Reset(context.Background())
	require.NoError(t, err)
	require.True(t, result.OK)
	require.EqualValues(t, 1, result.Counts["sites"])
	require.EqualValues(t, 1, result.Counts["certificates"])

	status, err := store.Status(context.Background())
	require.NoError(t, err)
	for kind, count := range status.Counts {
		require.Zero(t, count, "count %s after reset", kind)
	}

	// The node key and schema survive, so the database can be seeded again.
	storedKey, found, err := readMeta(store.DB(), metaKeyNodeKey)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "7", storedKey)
	_, err = store.Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)
}

// TestSeedPreservesExistingCertificateMaterial proves a metadata seed never
// touches the encrypted certificate resource. Certificate material may exist on
// a node that issued a certificate locally; seeding the controller metadata must
// leave it intact.
func TestSeedPreservesExistingCertificateMaterial(t *testing.T) {
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	resource := &model.CertificateResource{
		PrivateKey:        []byte("node-private-key"),
		Certificate:       []byte("node-certificate"),
		IssuerCertificate: []byte("node-issuer"),
		CSR:               []byte("node-csr"),
	}
	record := model.Cert{
		Name:     "example.com",
		Filename: "example.com",
		Domains:  []string{"example.com"},
		Resource: resource,
	}
	require.NoError(t, store.DB().Create(&record).Error)

	payload := SeedPayload{Certificates: []CertificateSeed{{
		Name:     "example.com",
		Filename: "example.com",
		Domains:  []string{"example.com", "www.example.com"},
		Status:   "success",
	}}}
	result, err := store.Seed(context.Background(), payload)
	require.NoError(t, err)
	require.Equal(t, 1, result.Counts["certificates"].Updated)

	var stored model.Cert
	require.NoError(t, store.DB().Where("filename = ?", "example.com").First(&stored).Error)
	require.Equal(t, []string{"example.com", "www.example.com"}, stored.Domains)
	require.NotNil(t, stored.Resource, "metadata seed must not clear certificate material")
	require.Equal(t, "node-private-key", string(stored.Resource.PrivateKey))
	require.Equal(t, "node-certificate", string(stored.Resource.Certificate))
}
