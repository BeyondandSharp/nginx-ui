package certnode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// secretPrivateKey is the marker the material tests look for in the database.
const secretPrivateKey = "-----BEGIN PRIVATE KEY-----\nSUPER-SECRET-CERT-KEY-MATERIAL\n-----END PRIVATE KEY-----\n"

// seedMaterial returns a material payload around one private key.
func seedMaterial(privateKey string) *SeedMaterial {
	return &SeedMaterial{
		Domain:            "example.com",
		PrivateKey:        []byte(privateKey),
		Certificate:       []byte("-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----\n"),
		IssuerCertificate: []byte("-----BEGIN CERTIFICATE-----\nISSUER\n-----END CERTIFICATE-----\n"),
		CSR:               []byte("-----BEGIN CERTIFICATE REQUEST-----\nCSR\n-----END CERTIFICATE REQUEST-----\n"),
	}
}

func TestSeedIsIdempotentAndUpsertsByFilename(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))

	first := SeedPayload{Certificates: []SeedCertificate{
		sampleSeedCert(testUIDA, "a.example.com"),
		sampleSeedCert(testUIDB, "b.example.com"),
	}}
	report, err := node.Seed(ctx, first)
	if err != nil {
		t.Fatalf("first Seed: %v", err)
	}
	if report.Created != 2 || report.Updated != 0 || report.Skipped != 0 {
		t.Fatalf("first report = %+v, want created 2", report)
	}

	report, err = node.Seed(ctx, first)
	if err != nil {
		t.Fatalf("second Seed: %v", err)
	}
	if report.Created != 0 || report.Updated != 0 || report.Skipped != 2 {
		t.Fatalf("second report = %+v, want skipped 2", report)
	}

	changed := SeedPayload{Certificates: []SeedCertificate{
		sampleSeedCert(testUIDA, "a.example.com"),
		sampleSeedCert(testUIDB, "b.example.com"),
	}}
	changed.Certificates[0].Name = "renamed"
	report, err = node.Seed(ctx, changed)
	if err != nil {
		t.Fatalf("changed Seed: %v", err)
	}
	if report.Created != 0 || report.Updated != 1 || report.Skipped != 1 {
		t.Fatalf("changed report = %+v, want updated 1 skipped 1", report)
	}

	// An empty uid falls back to the filename identity, so the record is
	// updated in place instead of duplicated.
	byFilename := SeedPayload{Certificates: []SeedCertificate{
		sampleSeedCert("", "b.example.com"),
	}}
	report, err = node.Seed(ctx, byFilename)
	if err != nil {
		t.Fatalf("filename Seed: %v", err)
	}
	if report.Created != 0 || report.Skipped != 1 {
		t.Fatalf("filename report = %+v, want skipped 1", report)
	}

	// An unknown uid with a known filename adopts the stored record instead of
	// creating a duplicate.
	unknownUID := SeedPayload{Certificates: []SeedCertificate{
		sampleSeedCert("99999999-9999-4999-8999-999999999999", "b.example.com"),
	}}
	report, err = node.Seed(ctx, unknownUID)
	if err != nil {
		t.Fatalf("unknown uid Seed: %v", err)
	}
	if report.Created != 0 || report.Skipped != 1 {
		t.Fatalf("unknown uid report = %+v, want skipped 1", report)
	}

	certs, err := node.List(ctx, ListQuery{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(certs) != 2 {
		t.Fatalf("record count = %d, want 2", len(certs))
	}
}

func TestSeedReplacesTheFileSet(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	record := sampleSeedCert(testUIDA, "a.example.com")
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	record.Files = nil
	report, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}})
	if err != nil {
		t.Fatalf("Seed without files: %v", err)
	}
	if report.Updated != 1 {
		t.Fatalf("report = %+v, want updated 1", report)
	}
	cert, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(cert.Files) != 0 {
		t.Fatalf("files = %+v, want an empty set", cert.Files)
	}
}

func TestSeedMaterialIsSealedAtRestAndRoundTrips(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	node, err := Open(ctx, Config{Root: root, NodeKey: "7", Sealer: fixedSealer(t)})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	record := sampleSeedCert(testUIDA, "a.example.com")
	record.Material = seedMaterial(secretPrivateKey)
	report, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if report.Created != 1 {
		t.Fatalf("report = %+v, want created 1", report)
	}
	// The seed report must never echo the material.
	rawReport, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if strings.Contains(string(rawReport), "SUPER-SECRET") {
		t.Fatalf("seed report leaks material: %s", rawReport)
	}

	material, err := node.Store().GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if string(material.PrivateKey) != secretPrivateKey {
		t.Fatalf("private key did not round trip")
	}
	if material.Domain != "example.com" {
		t.Fatalf("material domain = %q", material.Domain)
	}

	cert, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	rawCert, err := json.Marshal(cert)
	if err != nil {
		t.Fatalf("marshal certificate: %v", err)
	}
	if strings.Contains(string(rawCert), "SUPER-SECRET") {
		t.Fatalf("certificate record leaks material: %s", rawCert)
	}

	if err := node.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// The plaintext must not appear in the database file or its WAL sidecar.
	for _, path := range []string{node.Path(), node.Path() + "-wal"} {
		data, readErr := os.ReadFile(path)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		if strings.Contains(string(data), "SUPER-SECRET") {
			t.Fatalf("plaintext material found in %s", path)
		}
	}

	// Reopening with the same key reads the material back.
	reopened, err := Open(ctx, Config{Root: root, NodeKey: "7", Sealer: fixedSealer(t)})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	material, err = reopened.Store().GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("reopened GetMaterial: %v", err)
	}
	if string(material.PrivateKey) != secretPrivateKey {
		t.Fatalf("reopened private key did not round trip")
	}
}

func TestSeedMaterialRequiresSealer(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := sampleSeedCert(testUIDA, "a.example.com")
	record.Material = seedMaterial(secretPrivateKey)
	_, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}})
	if !errors.Is(err, certshard.ErrNoSealer) {
		t.Fatalf("Seed with material error = %v, want ErrNoSealer", err)
	}
	record.Material = nil
	report, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}})
	if err != nil {
		t.Fatalf("Seed metadata: %v", err)
	}
	if report.Created != 1 {
		t.Fatalf("metadata report = %+v, want created 1", report)
	}
}

func TestSeedMaterialRejectsWrongSealerAndTampering(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	node, err := Open(ctx, Config{Root: root, NodeKey: "7", Sealer: fixedSealer(t)})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	record := sampleSeedCert(testUIDA, "a.example.com")
	record.Material = seedMaterial(secretPrivateKey)
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if err := node.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	otherSealer, err := nodedb.NewAESSealer([]byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	wrongKey, err := Open(ctx, Config{Root: root, NodeKey: "7", Sealer: otherSealer})
	if err != nil {
		t.Fatalf("reopen with another key: %v", err)
	}
	if _, err := wrongKey.Store().GetMaterial(ctx, testUIDA); !errors.Is(err, nodedb.ErrDecrypt) {
		_ = wrongKey.Close()
		t.Fatalf("wrong key error = %v, want ErrDecrypt", err)
	}
	if err := wrongKey.Close(); err != nil {
		t.Fatalf("Close wrong key: %v", err)
	}

	tampered, err := Open(ctx, Config{Root: root, NodeKey: "7", Sealer: fixedSealer(t)})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer tampered.Close()
	var sealed string
	if err := tampered.DB().SQL().QueryRowContext(ctx,
		"SELECT sealed_material FROM certificates WHERE uid = ?", testUIDA).Scan(&sealed); err != nil {
		t.Fatalf("read sealed material: %v", err)
	}
	if sealed == "" {
		t.Fatalf("stored sealed material is empty")
	}
	replacement := "A"
	if strings.HasSuffix(sealed, replacement) {
		replacement = "B"
	}
	broken := sealed[:len(sealed)-1] + replacement
	if _, err := tampered.DB().SQL().ExecContext(ctx,
		"UPDATE certificates SET sealed_material = ? WHERE uid = ?", broken, testUIDA); err != nil {
		t.Fatalf("tamper sealed material: %v", err)
	}
	if _, err := tampered.Store().GetMaterial(ctx, testUIDA); !errors.Is(err, nodedb.ErrDecrypt) {
		t.Fatalf("tampered error = %v, want ErrDecrypt", err)
	}
}

func TestSeedMaterialUpdateChangesTheStoredMaterial(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	record := sampleSeedCert(testUIDA, "a.example.com")
	record.Material = seedMaterial(secretPrivateKey)
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	// Repeating the same material is a skip, not a rewrite.
	report, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}})
	if err != nil {
		t.Fatalf("Seed repeat: %v", err)
	}
	if report.Skipped != 1 || report.Updated != 0 {
		t.Fatalf("repeat report = %+v, want skipped 1", report)
	}

	const renewedKey = "-----BEGIN PRIVATE KEY-----\nRENEWED-CERT-KEY\n-----END PRIVATE KEY-----\n"
	record.Material = seedMaterial(renewedKey)
	report, err = node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}})
	if err != nil {
		t.Fatalf("Seed renewal: %v", err)
	}
	if report.Updated != 1 {
		t.Fatalf("renewal report = %+v, want updated 1", report)
	}
	material, err := node.Store().GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if string(material.PrivateKey) != renewedKey {
		t.Fatalf("material was not replaced")
	}
}

func TestSeedMaterialAcceptsControllerIssuerFieldName(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	params := map[string]any{
		"certificates": []any{map[string]any{
			"uid":      testUIDA,
			"filename": "a.example.com.conf",
			"material": map[string]any{
				"private_key":       "UFJJVkFURQ==",
				"certificate":       "Q0VSVA==",
				"issuerCertificate": "SVNTVUVS",
				"csr":               "Q1NS",
			},
		}},
	}
	var payload SeedPayload
	if err := DecodeParams(params, &payload); err != nil {
		t.Fatalf("DecodeParams: %v", err)
	}
	if _, err := node.Seed(ctx, payload); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	material, err := node.Store().GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if string(material.IssuerCertificate) != "ISSUER" {
		t.Fatalf("issuer certificate = %q, want ISSUER", material.IssuerCertificate)
	}
}
