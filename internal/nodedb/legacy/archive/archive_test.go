package archive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sampleArchive returns a minimal sealed archive with one site and one
// metadata-only certificate.
func sampleArchive(t *testing.T) *Archive {
	t.Helper()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	doc := &Archive{
		Metadata: Metadata{
			Format:    Format,
			CreatedAt: now,
			Source:    Source{AppVersion: "test", Database: "/var/lib/nginx-ui/database.db", NodeKey: "0"},
			Options:   Options{IncludeLocal: true},
		},
		NamespaceUIDs: []NamespaceMapping{{LegacyID: 7, NamespaceUID: DeriveNamespaceUID(7)}},
		Sites: []SiteRecord{{
			UID:          DeriveUID(UIDKindSite, 1),
			LegacyID:     1,
			Path:         "/etc/nginx/sites-available/example.conf",
			NamespaceUID: DeriveNamespaceUID(7),
			Description:  "example",
			SyncNodeIDs:  []uint64{5},
			CreatedAt:    now,
			UpdatedAt:    now,
		}},
		Streams:         []StreamRecord{},
		AccessLists:     []AccessListRecord{},
		UpstreamConfigs: []UpstreamConfigRecord{},
		Certificates: []CertificateRecord{{
			UID:                   DeriveUID(UIDKindCertificate, 1),
			LegacyID:              1,
			Name:                  "example",
			Filename:              "example.conf",
			SSLCertificatePath:    "/etc/nginx/ssl/example.pem",
			SSLCertificateKeyPath: "/etc/nginx/ssl/example.key",
			Domains:               []string{"example.com"},
			KeyType:               "RSA",
			SyncNodeIDs:           []uint64{},
			CreatedAt:             now,
			UpdatedAt:             now,
		}},
	}
	if err := doc.Seal(); err != nil {
		t.Fatalf("seal sample archive: %v", err)
	}
	return doc
}

func TestDeriveUIDIsDeterministicVersion5(t *testing.T) {
	cases := []struct {
		kind string
		id   uint64
		want string
	}{
		{UIDKindSite, 1, "e58a2cc4-4d9c-5e75-8645-d747f2cb54a4"},
		{UIDKindCertificate, 1, "4743de6b-1982-5801-b375-0e7854f206af"},
		{UIDKindNamespace, 7, "3dc8a636-b976-5d0c-bf21-d3830483b810"},
		{UIDKindAccessList, 2, "9b8c90b4-ed62-5e17-8eab-12439a13f154"},
	}
	for _, testCase := range cases {
		got := DeriveUID(testCase.kind, testCase.id)
		if got != testCase.want {
			t.Fatalf("DeriveUID(%q, %d) = %q, want %q", testCase.kind, testCase.id, got, testCase.want)
		}
		if got[14] != '5' {
			t.Fatalf("DeriveUID(%q, %d) = %q, want an RFC 4122 version 5 uid", testCase.kind, testCase.id, got)
		}
		switch got[19] {
		case '8', '9', 'a', 'b':
		default:
			t.Fatalf("DeriveUID(%q, %d) = %q, want the RFC 4122 variant", testCase.kind, testCase.id, got)
		}
		if again := DeriveUID(testCase.kind, testCase.id); again != got {
			t.Fatalf("DeriveUID is not stable: %q then %q", got, again)
		}
	}
	if DeriveNamespaceUID(7) != DeriveUID(UIDKindNamespace, 7) {
		t.Fatal("DeriveNamespaceUID does not use the namespace kind")
	}
	if DeriveUID(UIDKindSite, 1) == DeriveUID(UIDKindSite, 2) {
		t.Fatal("different legacy ids must produce different uids")
	}
}

func TestArchiveSealAndValidate(t *testing.T) {
	doc := sampleArchive(t)
	if err := doc.Validate(); err != nil {
		t.Fatalf("sealed archive did not validate: %v", err)
	}
	if doc.Metadata.Options.SecretPolicy != SecretPolicyMetadataOnly {
		t.Fatalf("secret policy = %q, want %q", doc.Metadata.Options.SecretPolicy, SecretPolicyMetadataOnly)
	}
	for _, table := range TableOrder {
		entry, ok := doc.Manifest.Tables[table]
		if !ok {
			t.Fatalf("manifest is missing table %q", table)
		}
		if entry.Hash == "" {
			t.Fatalf("manifest hash of %q is empty", table)
		}
	}
	if doc.Manifest.Tables[TableSites].Count != 1 {
		t.Fatalf("sites count = %d, want 1", doc.Manifest.Tables[TableSites].Count)
	}

	// A modified record payload no longer matches its per-record hash.
	tampered := sampleArchive(t)
	tampered.Sites[0].Description = "changed"
	if err := tampered.Validate(); err == nil || !strings.Contains(err.Error(), "content hash") {
		t.Fatalf("tampered record error = %v, want a content hash error", err)
	}

	// A modified manifest no longer matches the recomputed table hash.
	tampered = sampleArchive(t)
	entry := tampered.Manifest.Tables[TableSites]
	entry.Hash = strings.Repeat("0", 64)
	tampered.Manifest.Tables[TableSites] = entry
	if err := tampered.Validate(); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("tampered manifest error = %v, want a manifest error", err)
	}

	// A uid that does not follow the deterministic mapping is rejected even
	// when the per-record hash was recomputed.
	tampered = sampleArchive(t)
	tampered.Sites[0].LegacyID = 2
	if err := tampered.Seal(); err != nil {
		t.Fatalf("resign tampered archive: %v", err)
	}
	if err := tampered.Validate(); err == nil || !strings.Contains(err.Error(), "uid") {
		t.Fatalf("non-deterministic uid error = %v, want a uid error", err)
	}

	// A record that carries material contradicts the metadata-only policy.
	tampered = sampleArchive(t)
	tampered.Certificates[0].Material = &Material{PrivateKey: []byte("secret")}
	if err := tampered.Seal(); err == nil {
		t.Fatal("sealing a metadata-only archive with material succeeded")
	}
}

func TestArchiveWriteRead(t *testing.T) {
	doc := sampleArchive(t)
	path := filepath.Join(t.TempDir(), "archive", "export.json")
	if err := WriteFile(path, doc); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("archive mode = %04o, want 0600", mode)
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatalf("stat archive directory: %v", err)
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if strings.Contains(string(encoded), "\n") {
		t.Fatalf("archive is not encoded as compact JSON")
	}
	decoded, err := ReadFile(path)
	if err != nil {
		t.Fatalf("read archive back: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded archive did not validate: %v", err)
	}
	if err := decoded.Seal(); err != nil {
		t.Fatalf("reseal decoded archive: %v", err)
	}
	if decoded.Manifest.Tables[TableSites] != doc.Manifest.Tables[TableSites] {
		t.Fatalf("resealing changed the manifest: %+v then %+v", doc.Manifest.Tables[TableSites], decoded.Manifest.Tables[TableSites])
	}

	// WriteFile never overwrites an existing archive.
	if err := WriteFile(path, doc); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second write error = %v, want already exists", err)
	}
}

func TestDecodeRejectsWrongFormat(t *testing.T) {
	doc := sampleArchive(t)
	doc.Metadata.Format = "node-db-export/v0"
	if err := doc.Seal(); err != nil {
		t.Fatalf("seal: %v", err)
	}
	if err := doc.Validate(); err == nil || !strings.Contains(err.Error(), Format) {
		t.Fatalf("wrong format error = %v", err)
	}
}
