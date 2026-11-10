package certshard

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

// Fixed external identities used by the tests.
const (
	testUIDA = "11111111-1111-4111-8111-111111111111"
	testUIDB = "22222222-2222-4222-8222-222222222222"
	testUIDC = "33333333-3333-4333-8333-333333333333"
	testUIDD = "44444444-4444-4444-8444-444444444444"
	testUIDE = "55555555-5555-4555-8555-555555555555"
)

// testNow is the deterministic clock used by the store tests.
func testNow() time.Time {
	return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
}

// newSealer returns a real AES-256-GCM sealer with a random key.
func newSealer(t *testing.T) nodedb.Sealer {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	sealer, err := nodedb.NewAESSealer(key)
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	return sealer
}

// withSealer returns a config tuner that installs a fresh AES sealer.
func withSealer(t *testing.T) func(*nodedb.Config) {
	t.Helper()
	sealer := newSealer(t)
	return func(cfg *nodedb.Config) {
		cfg.Sealer = sealer
	}
}

// openBareDB opens a node database without registering this shard.
func openBareDB(t *testing.T, tune ...func(*nodedb.Config)) *nodedb.DB {
	t.Helper()
	return openBareDBAt(t, filepath.Join(t.TempDir(), "node.db"), tune...)
}

// openBareDBAt opens a node database at an explicit path without registering
// this shard.
func openBareDBAt(t *testing.T, path string, tune ...func(*nodedb.Config)) *nodedb.DB {
	t.Helper()
	cfg := nodedb.Config{Path: path, NodeKey: "node-cert"}
	for _, apply := range tune {
		apply(&cfg)
	}
	db, err := nodedb.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("nodedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// openShardDB opens a node database, registers the shard and applies the
// migrations.
func openShardDB(t *testing.T, tune ...func(*nodedb.Config)) *nodedb.DB {
	t.Helper()
	return openShardDBAt(t, filepath.Join(t.TempDir(), "node.db"), tune...)
}

// openShardDBAt opens a node database at an explicit path, registers the shard
// and applies the migrations.
func openShardDBAt(t *testing.T, path string, tune ...func(*nodedb.Config)) *nodedb.DB {
	t.Helper()
	db := openBareDBAt(t, path, tune...)
	if err := Register(db); err != nil {
		t.Fatalf("certshard.Register: %v", err)
	}
	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db
}

// newTestStore opens a migrated node database and a store with a fixed clock.
func newTestStore(t *testing.T, tune ...func(*nodedb.Config)) (*nodedb.DB, *Store) {
	t.Helper()
	return newTestStoreAt(t, filepath.Join(t.TempDir(), "node.db"), tune...)
}

// newTestStoreAt opens a migrated node database at an explicit path and a store
// with a fixed clock.
func newTestStoreAt(t *testing.T, path string, tune ...func(*nodedb.Config)) (*nodedb.DB, *Store) {
	t.Helper()
	db := openShardDBAt(t, path, tune...)
	store, err := New(db)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store.now = testNow
	return db, store
}

// sampleCert returns a representative certificate record.
func sampleCert(uid, name string) Cert {
	return Cert{
		UID:                   uid,
		Name:                  name,
		Filename:              name + ".conf",
		SSLCertificatePath:    "/etc/nginx/ssl/" + name + ".pem",
		SSLCertificateKeyPath: "/etc/nginx/ssl/" + name + ".key",
		Fingerprint:           "AA:BB:CC:DD",
		Domains:               []string{name + ".example.com"},
		AutoCert:              1,
		ChallengeMethod:       "http01",
		Profile:               "shortlived",
		KeyType:               "ec256",
		IssueNodeID:           0,
		SyncNodeIDs:           []uint64{2, 3},
		Status:                "success",
	}
}

// sampleMaterial returns representative certificate material.
func sampleMaterial() Material {
	return Material{
		Domain:            "alpha.example.com",
		PrivateKey:        []byte("-----BEGIN PRIVATE KEY-----\nsecret-key-material\n-----END PRIVATE KEY-----\n"),
		Certificate:       []byte("-----BEGIN CERTIFICATE-----\ncertificate-body\n-----END CERTIFICATE-----\n"),
		IssuerCertificate: []byte("-----BEGIN CERTIFICATE-----\nissuer-body\n-----END CERTIFICATE-----\n"),
		CSR:               []byte("-----BEGIN CERTIFICATE REQUEST-----\ncsr-body\n-----END CERTIFICATE REQUEST-----\n"),
	}
}

// countCertFiles counts the cert_files rows of one record.
func countCertFiles(t *testing.T, db *nodedb.DB, uid string) int {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow("SELECT count(*) FROM cert_files WHERE cert_uid = ?", uid).Scan(&count); err != nil {
		t.Fatalf("count cert_files: %v", err)
	}
	return count
}

// countCertificates counts the certificate rows.
func countCertificates(t *testing.T, db *nodedb.DB) int {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow("SELECT count(*) FROM certificates").Scan(&count); err != nil {
		t.Fatalf("count certificates: %v", err)
	}
	return count
}

// assertUIDs checks the uid sequence of a list result.
func assertUIDs(t *testing.T, certs []Cert, want ...string) {
	t.Helper()
	if len(certs) != len(want) {
		t.Fatalf("got %d records, want %d", len(certs), len(want))
	}
	for index := range want {
		if certs[index].UID != want[index] {
			t.Errorf("record %d uid = %q, want %q", index, certs[index].UID, want[index])
		}
	}
}
