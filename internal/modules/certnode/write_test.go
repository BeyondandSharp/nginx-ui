package certnode

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// createTestRecord returns a representative certs.create/certs.update record.
func createTestRecord(certificatePath, keyPath string) SeedCertificate {
	return SeedCertificate{
		Name:                  "write.example.com",
		Filename:              "write.example.com.conf",
		SSLCertificatePath:    certificatePath,
		SSLCertificateKeyPath: keyPath,
		Domains:               []string{"write.example.com"},
		AutoCert:              1,
		ChallengeMethod:       "http01",
		KeyType:               "P256",
		IssueNodeID:           7,
		SyncNodeIDs:           []uint64{7},
	}
}

// testCertificatePairPEM returns a self-signed certificate PEM valid until
// notAfter and its matching PKCS#8 private key PEM.
func testCertificatePairPEM(t *testing.T, notAfter time.Time) ([]byte, []byte, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "write.example.com"},
		DNSNames:     []string{"write.example.com"},
		NotBefore:    notAfter.Add(-90 * 24 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certificatePEM, keyPEM, leaf
}

// requireFileMode asserts the permission bits of one written file.
func requireFileMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != want {
		t.Fatalf("%s mode = %04o, want %04o", path, mode, want)
	}
}

func TestCreateCertificateWithoutFiles(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := createTestRecord("/etc/nginx/ssl/create.pem", "/etc/nginx/ssl/create.key")
	record.Payload = certshard.Payload{"must_staple": json.RawMessage("true")}

	view, err := node.Create(ctx, CreateRequest{Record: record})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := certshard.NormalizeUID(view.UID); err != nil {
		t.Fatalf("created uid %q is not a normalized uuid: %v", view.UID, err)
	}
	if view.LegacyID == nil || *view.LegacyID != 1 {
		t.Fatalf("legacy_id = %v, want 1", view.LegacyID)
	}
	if view.Name != record.Name || view.Filename != record.Filename {
		t.Fatalf("created record = %+v, want the request fields", view.Cert)
	}
	if view.SSLCertificatePath != record.SSLCertificatePath || view.SSLCertificateKeyPath != record.SSLCertificateKeyPath {
		t.Fatalf("created paths = %q/%q", view.SSLCertificatePath, view.SSLCertificateKeyPath)
	}
	if len(view.Files) != 0 {
		t.Fatalf("created files = %+v, want none", view.Files)
	}
	var legacy int64
	if err := json.Unmarshal(view.Payload[LegacyIDKey], &legacy); err != nil || legacy != 1 {
		t.Fatalf("payload.%s = %s (err %v), want 1", LegacyIDKey, view.Payload[LegacyIDKey], err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal CertView: %v", err)
	}
	if strings.Contains(string(raw), "BEGIN PRIVATE KEY") || strings.Contains(string(raw), "private_key") {
		t.Fatalf("CertView leaks key material: %s", raw)
	}
}

func TestCreateCertificateWritesFiles(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	certificatePEM, keyPEM, leaf := testCertificatePairPEM(t, time.Now().Add(24*time.Hour))
	dir := t.TempDir()
	root := filepath.Join(dir, "nested")
	certificatePath := filepath.Join(root, "create.pem")
	keyPath := filepath.Join(root, "create.key")
	record := createTestRecord(certificatePath, keyPath)
	record.Fingerprint = "AA:BB:CC:DD"

	view, err := node.Create(ctx, CreateRequest{
		Record:         record,
		CertificatePEM: string(certificatePEM),
		KeyPEM:         string(keyPEM),
		AllowedRoots:   []string{dir},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if view.Fingerprint != sha256Hex(leaf.Raw) {
		t.Fatalf("fingerprint = %q, want the sha256 DER hex", view.Fingerprint)
	}
	requireFileMode(t, root, 0o755)
	requireFileMode(t, certificatePath, 0o644)
	requireFileMode(t, keyPath, 0o600)
	writtenCertificate, err := os.ReadFile(certificatePath)
	if err != nil {
		t.Fatalf("read written certificate: %v", err)
	}
	if string(writtenCertificate) != string(certificatePEM) {
		t.Fatalf("written certificate does not match the request")
	}
	writtenKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read written key: %v", err)
	}
	if string(writtenKey) != string(keyPEM) {
		t.Fatalf("written key does not match the request")
	}
	files := make(map[string]certshard.CertFile, len(view.Files))
	for _, file := range view.Files {
		files[file.Kind] = file
	}
	certificateFile := files[certshard.FileKindCertificate]
	if certificateFile.Path != certificatePath || certificateFile.SHA256 != sha256Hex(certificatePEM) || certificateFile.Size != int64(len(certificatePEM)) {
		t.Fatalf("certificate file metadata = %+v", certificateFile)
	}
	keyFile := files[certshard.FileKindPrivateKey]
	if keyFile.Path != keyPath || keyFile.SHA256 != sha256Hex(keyPEM) || keyFile.Size != int64(len(keyPEM)) {
		t.Fatalf("private key file metadata = %+v", keyFile)
	}
	if certificateFile.UpdatedAt == nil || keyFile.UpdatedAt == nil {
		t.Fatalf("written file metadata has no updated_at: %+v/%+v", certificateFile, keyFile)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal CertView: %v", err)
	}
	if strings.Contains(string(raw), string(keyPEM)) || strings.Contains(string(raw), string(certificatePEM)) {
		t.Fatalf("create response leaks PEM material")
	}
	if err := node.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, path := range []string{node.Path(), node.Path() + "-wal"} {
		data, readErr := os.ReadFile(path)
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		if strings.Contains(string(data), string(keyPEM)) || strings.Contains(string(data), "BEGIN PRIVATE KEY") {
			t.Fatalf("plaintext private key found in %s", path)
		}
	}
}

func TestCreateCertificateRejectsOutsideAllowedRoots(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	certificatePEM, keyPEM, _ := testCertificatePairPEM(t, time.Now().Add(24*time.Hour))
	dir := t.TempDir()
	allowed := t.TempDir()
	certificatePath := filepath.Join(dir, "rejected.pem")
	keyPath := filepath.Join(dir, "rejected.key")
	record := createTestRecord(certificatePath, keyPath)

	_, err := node.Create(ctx, CreateRequest{
		Record:         record,
		CertificatePEM: string(certificatePEM),
		KeyPEM:         string(keyPEM),
		AllowedRoots:   []string{allowed},
	})
	if err == nil || !strings.Contains(err.Error(), "not under an allowed root") {
		t.Fatalf("cross-root error = %v, want an allowed root rejection", err)
	}
	for _, path := range []string{certificatePath, keyPath} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("%s was written outside the allowed roots (err = %v)", path, statErr)
		}
	}
	_, err = node.Create(ctx, CreateRequest{
		Record:         record,
		CertificatePEM: string(certificatePEM),
		KeyPEM:         string(keyPEM),
	})
	if err == nil || !strings.Contains(err.Error(), "allowed_roots is required") {
		t.Fatalf("missing roots error = %v, want an allowed_roots requirement", err)
	}
}

func TestCreateCertificateRejectsInvalidPairs(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	certificatePEM, keyPEM, _ := testCertificatePairPEM(t, time.Now().Add(24*time.Hour))
	_, otherKeyPEM, _ := testCertificatePairPEM(t, time.Now().Add(24*time.Hour))
	record := createTestRecord("/etc/nginx/ssl/pair.pem", "/etc/nginx/ssl/pair.key")

	_, err := node.Create(ctx, CreateRequest{Record: record, CertificatePEM: string(certificatePEM)})
	if err == nil || !strings.Contains(err.Error(), "must be supplied together") {
		t.Fatalf("incomplete pair error = %v, want a pairing requirement", err)
	}
	_, err = node.Create(ctx, CreateRequest{
		Record:         record,
		CertificatePEM: string(certificatePEM),
		KeyPEM:         string(otherKeyPEM),
	})
	if err == nil || !strings.Contains(err.Error(), "do not match") {
		t.Fatalf("mismatched pair error = %v, want a mismatch", err)
	}
	_, err = node.Create(ctx, CreateRequest{
		Record:         record,
		CertificatePEM: "not a pem",
		KeyPEM:         string(keyPEM),
	})
	if err == nil || !strings.Contains(err.Error(), "no PEM block") {
		t.Fatalf("invalid certificate error = %v, want a PEM block error", err)
	}
}

func TestCreateCertificateRejectsProvidedIdentity(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := createTestRecord("/etc/nginx/ssl/identity.pem", "/etc/nginx/ssl/identity.key")
	record.UID = testUIDA
	if _, err := node.Create(ctx, CreateRequest{Record: record}); err == nil || !strings.Contains(err.Error(), "record.uid") {
		t.Fatalf("provided uid error = %v", err)
	}
	record = createTestRecord("/etc/nginx/ssl/identity.pem", "/etc/nginx/ssl/identity.key")
	legacyID := int64(5)
	record.LegacyID = &legacyID
	if _, err := node.Create(ctx, CreateRequest{Record: record}); err == nil || !strings.Contains(err.Error(), "record.legacy_id") {
		t.Fatalf("provided legacy id error = %v", err)
	}
	record = createTestRecord("/etc/nginx/ssl/identity.pem", "/etc/nginx/ssl/identity.key")
	record.Payload = certshard.Payload{LegacyIDKey: json.RawMessage("5")}
	if _, err := node.Create(ctx, CreateRequest{Record: record}); err == nil || !strings.Contains(err.Error(), "payload.legacy_id") {
		t.Fatalf("provided payload legacy id error = %v", err)
	}
}

func TestCreateCertificateAllocatesLegacyIDs(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	want := []int64{1, 2, 3}
	for index, expected := range want {
		record := createTestRecord(
			fmt.Sprintf("/etc/nginx/ssl/create-%d.pem", index),
			fmt.Sprintf("/etc/nginx/ssl/create-%d.key", index),
		)
		view, err := node.Create(ctx, CreateRequest{Record: record})
		if err != nil {
			t.Fatalf("Create %d: %v", index, err)
		}
		if view.LegacyID == nil || *view.LegacyID != expected {
			t.Fatalf("create %d legacy_id = %v, want %d", index, view.LegacyID, expected)
		}
	}

	// A node that already carries controller legacy ids continues after the
	// highest stored id instead of restarting at one.
	seededNode, _ := openTestNode(t, "8", nil)
	legacyID := int64(41)
	seedRecord := sampleSeedCert(testUIDA, "seeded.example.com")
	seedRecord.LegacyID = &legacyID
	if _, err := seededNode.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{seedRecord}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	for index, expected := range []int64{42, 43} {
		record := createTestRecord(
			fmt.Sprintf("/etc/nginx/ssl/seed-%d.pem", index),
			fmt.Sprintf("/etc/nginx/ssl/seed-%d.key", index),
		)
		view, err := seededNode.Create(ctx, CreateRequest{Record: record})
		if err != nil {
			t.Fatalf("seeded Create %d: %v", index, err)
		}
		if view.LegacyID == nil || *view.LegacyID != expected {
			t.Fatalf("seeded create %d legacy_id = %v, want %d", index, view.LegacyID, expected)
		}
	}
}

func TestUpdateCertificateMetadataOnly(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := createTestRecord("/etc/nginx/ssl/update.pem", "/etc/nginx/ssl/update.key")
	record.Fingerprint = "AA:BB:CC:DD"
	record.Status = "success"
	record.Payload = certshard.Payload{"must_staple": json.RawMessage("true")}
	created, err := node.Create(ctx, CreateRequest{Record: record})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	update := createTestRecord("/etc/nginx/ssl/update.pem", "/etc/nginx/ssl/update.key")
	update.Name = "renamed.example.com"
	update.Filename = "renamed.example.com.conf"
	update.Domains = []string{"renamed.example.com", "www.renamed.example.com"}
	update.AutoCert = 2
	update.ChallengeMethod = "dns01"
	update.Profile = "shortlived"
	update.KeyType = "RSA2048"
	update.IssueNodeID = 9
	update.SyncNodeIDs = []uint64{9, 10}
	update.Payload = certshard.Payload{"enable_common_name": json.RawMessage("true")}
	view, err := node.Update(ctx, UpdateRequest{UID: created.UID, Record: update})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if view.UID != created.UID {
		t.Fatalf("uid = %q, want the stored %q", view.UID, created.UID)
	}
	if view.LegacyID == nil || created.LegacyID == nil || *view.LegacyID != *created.LegacyID {
		t.Fatalf("legacy_id = %v, want the stored %v", view.LegacyID, created.LegacyID)
	}
	if view.Name != update.Name || view.Filename != update.Filename {
		t.Fatalf("updated name/filename = %q/%q", view.Name, view.Filename)
	}
	if view.AutoCert != update.AutoCert || view.ChallengeMethod != update.ChallengeMethod ||
		view.Profile != update.Profile || view.KeyType != update.KeyType {
		t.Fatalf("updated auto-cert fields = %+v", view.Cert)
	}
	if view.IssueNodeID != update.IssueNodeID || len(view.SyncNodeIDs) != 2 {
		t.Fatalf("updated issue/sync nodes = %d/%v", view.IssueNodeID, view.SyncNodeIDs)
	}
	if view.Status != "success" || view.Fingerprint != "AA:BB:CC:DD" {
		t.Fatalf("node-owned status/fingerprint changed: %q/%q", view.Status, view.Fingerprint)
	}
	if len(view.Files) != 0 {
		t.Fatalf("metadata-only update files = %+v, want none", view.Files)
	}
	var mustStaple, commonName bool
	if err := json.Unmarshal(view.Payload["must_staple"], &mustStaple); err != nil || mustStaple {
		t.Fatalf("payload.must_staple = %s (err %v), want false", view.Payload["must_staple"], err)
	}
	if err := json.Unmarshal(view.Payload["enable_common_name"], &commonName); err != nil || !commonName {
		t.Fatalf("payload.enable_common_name = %s (err %v), want true", view.Payload["enable_common_name"], err)
	}
	var legacy int64
	if err := json.Unmarshal(view.Payload[LegacyIDKey], &legacy); err != nil || legacy != *created.LegacyID {
		t.Fatalf("payload.%s = %s, want the stored legacy id", LegacyIDKey, view.Payload[LegacyIDKey])
	}
}

func TestUpdateCertificateWithNewFiles(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	created, err := node.Create(ctx, CreateRequest{Record: createTestRecord("/etc/nginx/ssl/old.pem", "/etc/nginx/ssl/old.key")})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	certificatePEM, keyPEM, leaf := testCertificatePairPEM(t, time.Now().Add(48*time.Hour))
	dir := t.TempDir()
	certificatePath := filepath.Join(dir, "updated.pem")
	keyPath := filepath.Join(dir, "updated.key")
	record := createTestRecord(certificatePath, keyPath)
	record.Name = "updated.example.com"

	view, err := node.Update(ctx, UpdateRequest{
		LegacyID:       created.LegacyID,
		Record:         record,
		CertificatePEM: string(certificatePEM),
		KeyPEM:         string(keyPEM),
		AllowedRoots:   []string{dir},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if view.UID != created.UID || view.LegacyID == nil || *view.LegacyID != *created.LegacyID {
		t.Fatalf("update identity changed: uid %q legacy %v", view.UID, view.LegacyID)
	}
	if view.Fingerprint != sha256Hex(leaf.Raw) {
		t.Fatalf("fingerprint = %q, want the sha256 DER hex", view.Fingerprint)
	}
	requireFileMode(t, certificatePath, 0o644)
	requireFileMode(t, keyPath, 0o600)
	writtenCertificate, err := os.ReadFile(certificatePath)
	if err != nil {
		t.Fatalf("read written certificate: %v", err)
	}
	if string(writtenCertificate) != string(certificatePEM) {
		t.Fatalf("written certificate does not match the request")
	}
	writtenKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read written key: %v", err)
	}
	if string(writtenKey) != string(keyPEM) {
		t.Fatalf("written key does not match the request")
	}
	files := make(map[string]certshard.CertFile, len(view.Files))
	for _, file := range view.Files {
		files[file.Kind] = file
	}
	if file := files[certshard.FileKindCertificate]; file.Path != certificatePath || file.SHA256 != sha256Hex(certificatePEM) {
		t.Fatalf("certificate file metadata = %+v", file)
	}
	if file := files[certshard.FileKindPrivateKey]; file.Path != keyPath || file.SHA256 != sha256Hex(keyPEM) {
		t.Fatalf("private key file metadata = %+v", file)
	}
	if len(view.Files) != 2 {
		t.Fatalf("file update left stale file metadata: %+v", view.Files)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal CertView: %v", err)
	}
	if strings.Contains(string(raw), string(keyPEM)) || strings.Contains(string(raw), "BEGIN PRIVATE KEY") {
		t.Fatalf("update response leaks key material")
	}
}

func TestUpdateCertificateMissingRecord(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := createTestRecord("/etc/nginx/ssl/missing.pem", "/etc/nginx/ssl/missing.key")
	if _, err := node.Update(ctx, UpdateRequest{UID: testUIDA, Record: record}); !IsNotFound(err) {
		t.Fatalf("missing uid error = %v, want not found", err)
	}
	legacyID := int64(99)
	if _, err := node.Update(ctx, UpdateRequest{LegacyID: &legacyID, Record: record}); !IsNotFound(err) {
		t.Fatalf("missing legacy id error = %v, want not found", err)
	}
	if _, err := node.Update(ctx, UpdateRequest{Record: record}); err == nil || !strings.Contains(err.Error(), "params.uid or params.legacy_id") {
		t.Fatalf("missing selector error = %v", err)
	}
}

// TestUpdateCertificateMergesControllerPayloadKeys proves the update action
// writes the controller configuration references explicitly, clears the known
// boolean flags that the request omits, and keeps unrelated payload keys.
func TestUpdateCertificateMergesControllerPayloadKeys(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := createTestRecord("/etc/nginx/ssl/payload.pem", "/etc/nginx/ssl/payload.key")
	record.Payload = certshard.Payload{
		"dns_credential_id":          json.RawMessage("3"),
		"acme_user_id":               json.RawMessage("4"),
		"must_staple":                json.RawMessage("true"),
		"lego_disable_cname_support": json.RawMessage("true"),
		"log":                        json.RawMessage("\"issuance log\""),
	}
	created, err := node.Create(ctx, CreateRequest{Record: record})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	update := createTestRecord("/etc/nginx/ssl/payload.pem", "/etc/nginx/ssl/payload.key")
	update.Payload = certshard.Payload{
		"dns_credential_id":  json.RawMessage("7"),
		"acme_user_id":       json.RawMessage("8"),
		"enable_common_name": json.RawMessage("true"),
	}
	view, err := node.Update(ctx, UpdateRequest{UID: created.UID, Record: update})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	var dnsCredentialID, acmeUserID int64
	if err := json.Unmarshal(view.Payload["dns_credential_id"], &dnsCredentialID); err != nil || dnsCredentialID != 7 {
		t.Fatalf("payload.dns_credential_id = %s (err %v), want 7", view.Payload["dns_credential_id"], err)
	}
	if err := json.Unmarshal(view.Payload["acme_user_id"], &acmeUserID); err != nil || acmeUserID != 8 {
		t.Fatalf("payload.acme_user_id = %s (err %v), want 8", view.Payload["acme_user_id"], err)
	}
	var mustStaple, commonName, disableCNAME bool
	if err := json.Unmarshal(view.Payload["must_staple"], &mustStaple); err != nil || mustStaple {
		t.Fatalf("payload.must_staple = %s (err %v), want false", view.Payload["must_staple"], err)
	}
	if err := json.Unmarshal(view.Payload["enable_common_name"], &commonName); err != nil || !commonName {
		t.Fatalf("payload.enable_common_name = %s (err %v), want true", view.Payload["enable_common_name"], err)
	}
	if err := json.Unmarshal(view.Payload["lego_disable_cname_support"], &disableCNAME); err != nil || disableCNAME {
		t.Fatalf("payload.lego_disable_cname_support = %s (err %v), want false", view.Payload["lego_disable_cname_support"], err)
	}
	if string(view.Payload["log"]) != "\"issuance log\"" {
		t.Fatalf("payload.log = %s, want the unrelated key preserved", view.Payload["log"])
	}
	var legacy int64
	if err := json.Unmarshal(view.Payload[LegacyIDKey], &legacy); err != nil || created.LegacyID == nil || legacy != *created.LegacyID {
		t.Fatalf("payload.%s = %s, want the stored legacy id", LegacyIDKey, view.Payload[LegacyIDKey])
	}
}

// TestUpdateCertificateRejectsInvalidControllerReferencePayload proves a
// malformed dns_credential_id/acme_user_id is rejected before the record is
// written.
func TestUpdateCertificateRejectsInvalidControllerReferencePayload(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	created, err := node.Create(ctx, CreateRequest{Record: createTestRecord("/etc/nginx/ssl/ref.pem", "/etc/nginx/ssl/ref.key")})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for key, raw := range map[string]string{
		"dns_credential_id": "-1",
		"acme_user_id":      "1.5",
	} {
		t.Run(key, func(t *testing.T) {
			update := createTestRecord("/etc/nginx/ssl/ref.pem", "/etc/nginx/ssl/ref.key")
			update.Payload = certshard.Payload{key: json.RawMessage(raw)}
			if _, err := node.Update(ctx, UpdateRequest{UID: created.UID, Record: update}); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("invalid %s error = %v", key, err)
			}
		})
	}
}
