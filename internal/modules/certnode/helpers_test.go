package certnode

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

// Fixed external identities used by the tests.
const (
	testUIDA = "11111111-1111-4111-8111-111111111111"
	testUIDB = "22222222-2222-4222-8222-222222222222"
	testUIDC = "33333333-3333-4333-8333-333333333333"
)

// testNow is the deterministic clock used by the renewal tests.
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

// fixedSealer returns a sealer with a fixed key so a reopened database can read
// the material this process wrote.
func fixedSealer(t *testing.T) nodedb.Sealer {
	t.Helper()
	sealer, err := nodedb.NewAESSealer([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	return sealer
}

// openTestNode opens a migrated node database in a temporary root and closes it
// at the end of the test.
func openTestNode(t *testing.T, nodeKey string, sealer nodedb.Sealer) (*Node, string) {
	t.Helper()
	root := t.TempDir()
	node, err := Open(context.Background(), Config{Root: root, NodeKey: nodeKey, Sealer: sealer})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = node.Close() })
	return node, root
}

// sampleSeedCert returns a representative seed record without material.
func sampleSeedCert(uid, name string) SeedCertificate {
	return SeedCertificate{
		UID:                   uid,
		Name:                  name,
		Filename:              name + ".conf",
		SSLCertificatePath:    "/etc/nginx/ssl/" + name + ".pem",
		SSLCertificateKeyPath: "/etc/nginx/ssl/" + name + ".key",
		Fingerprint:           "AA:BB:CC:DD",
		Domains:               []string{name + ".example.com"},
		AutoCert:              1,
		ChallengeMethod:       "http01",
		KeyType:               "P256",
		IssueNodeID:           7,
		SyncNodeIDs:           []uint64{7},
		Status:                "success",
		Files: []SeedFile{
			{Kind: "certificate", Path: "/etc/nginx/ssl/" + name + ".pem", SHA256: "abc", Size: 10},
			{Kind: "private_key", Path: "/etc/nginx/ssl/" + name + ".key", SHA256: "def", Size: 20},
		},
	}
}
