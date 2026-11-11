package certnode

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
)

// fakeRenewer records the renewal request and returns a fixed result.
type fakeRenewer struct {
	calls   int
	request RenewRequest
	result  certificate.Resource
	err     error
}

// Renew implements Renewer.
func (f *fakeRenewer) Renew(_ context.Context, request RenewRequest) (certificate.Resource, error) {
	f.calls++
	f.request = request
	if f.err != nil {
		return certificate.Resource{}, f.err
	}
	return f.result, nil
}

// newRenewalKey returns a fresh P-256 private key.
func newRenewalKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

// renewalKeyPEM returns the PKCS#8 PEM of a key with a plaintext marker appended
// outside the PEM block. The marker lets the leak tests search the database and
// WAL files for the private key.
func renewalKeyPEM(t *testing.T, key *ecdsa.PrivateKey, marker string) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return append(encoded, []byte("\n# "+marker+"\n")...)
}

// renewalCertPEM returns a self-signed PEM certificate.
func renewalCertPEM(t *testing.T, key *ecdsa.PrivateKey, notBefore, notAfter time.Time, domains []string) ([]byte, time.Time) {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: domains[0]},
		DNSNames:     domains,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), notAfter.UTC()
}

// renewalCSRPEM returns a PEM encoded CSR for the key.
func renewalCSRPEM(t *testing.T, key *ecdsa.PrivateKey, domains []string) []byte {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: domains[0]},
		DNSNames: domains,
	}, key)
	if err != nil {
		t.Fatalf("create CSR: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

// renewalFixture is one seeded renewable certificate.
type renewalFixture struct {
	certPath   string
	keyPath    string
	oldKeyPEM  []byte
	oldCertPEM []byte
	issuerPEM  []byte
	csrPEM     []byte
	notAfter   time.Time
}

// seedRenewalFixture seeds a certificate with sealed material and recorded
// output paths for a renewal test.
func seedRenewalFixture(t *testing.T, node *Node, uid string, legacy *int64, notAfter time.Time) renewalFixture {
	t.Helper()
	ctx := context.Background()
	oldKey := newRenewalKey(t)
	oldKeyPEM := renewalKeyPEM(t, oldKey, "CERTNODE-SECRET-OLD-"+uid)
	oldCertPEM, normalizedNotAfter := renewalCertPEM(t, oldKey, notAfter.Add(-90*24*time.Hour), notAfter, []string{"renew.example.com"})
	directory := filepath.Join(t.TempDir(), "nested")
	fixture := renewalFixture{
		certPath:   filepath.Join(directory, "fullchain.pem"),
		keyPath:    filepath.Join(directory, "private.key"),
		oldKeyPEM:  oldKeyPEM,
		oldCertPEM: oldCertPEM,
		issuerPEM:  oldCertPEM,
		csrPEM:     renewalCSRPEM(t, oldKey, []string{"renew.example.com"}),
		notAfter:   normalizedNotAfter,
	}
	record := sampleSeedCert(uid, "renew.example.com")
	record.Domains = []string{"renew.example.com"}
	record.SSLCertificatePath = fixture.certPath
	record.SSLCertificateKeyPath = fixture.keyPath
	record.LegacyID = legacy
	record.Files = []SeedFile{
		{Kind: certshard.FileKindCertificate, Path: fixture.certPath},
		{Kind: certshard.FileKindPrivateKey, Path: fixture.keyPath},
	}
	record.Payload = certshard.Payload{
		"cert_url":        []byte(`"https://acme.example/cert/old"`),
		"preferred_chain": []byte(`"ISRG Root X1"`),
	}
	record.Material = &SeedMaterial{
		Domain:            "renew.example.com",
		PrivateKey:        fixture.oldKeyPEM,
		Certificate:       fixture.oldCertPEM,
		IssuerCertificate: fixture.issuerPEM,
		CSR:               fixture.csrPEM,
	}
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	return fixture
}

// renewedLegoResult builds a lego result with new key material.
func renewedLegoResult(t *testing.T, notBefore, notAfter time.Time) (certificate.Resource, []byte, []byte) {
	t.Helper()
	newKey := newRenewalKey(t)
	newKeyPEM := renewalKeyPEM(t, newKey, "CERTNODE-SECRET-NEW")
	newCertPEM, _ := renewalCertPEM(t, newKey, notBefore, notAfter, []string{"renew.example.com"})
	return certificate.Resource{
		ID:                "renewed-resource",
		Domains:           []string{"renew.example.com"},
		KeyType:           certcrypto.EC256,
		PreferredChain:    "ISRG Root X1",
		CertURL:           "https://acme.example/cert/new",
		CertStableURL:     "https://acme.example/cert/stable",
		PrivateKey:        newKeyPEM,
		Certificate:       newCertPEM,
		IssuerCertificate: newCertPEM,
		CSR:               renewalCSRPEM(t, newKey, []string{"renew.example.com"}),
	}, newKeyPEM, newCertPEM
}

// leafFingerprint returns the controller fingerprint format of a PEM bundle.
func leafFingerprint(t *testing.T, data []byte) string {
	t.Helper()
	leaf, err := certcrypto.ParsePEMCertificate(data)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	sum := sha256.Sum256(leaf.Raw)
	return hex.EncodeToString(sum[:])
}

// assertFileLacks fails when path exists and contains needle.
func assertFileLacks(t *testing.T, path, needle string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if strings.Contains(string(data), needle) {
		t.Fatalf("%s contains plaintext private key material", path)
	}
}

func TestRenewalRunRenewsUpdatesRecordAndSealsMaterial(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	fixture := seedRenewalFixture(t, node, testUIDA, legacyIDPointer(321), now.Add(10*24*time.Hour))

	newNotAfter := now.Add(90 * 24 * time.Hour)
	result, newKeyPEM, newCertPEM := renewedLegoResult(t, now, newNotAfter)
	renewer := &fakeRenewer{result: result}
	capability := validCapability(t)

	report, err := node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: capability,
		Options:    RenewalRunOptions{Force: true},
		now:        now,
	}, renewer)
	if err != nil {
		t.Fatalf("RenewalRunWith: %v", err)
	}
	if !report.OK || !report.Renewed || report.UID != testUIDA {
		t.Fatalf("report = %+v", report)
	}
	if report.LegacyID == nil || *report.LegacyID != 321 {
		t.Fatalf("report legacy id = %v", report.LegacyID)
	}
	if report.NotAfter == nil || !report.NotAfter.Equal(newNotAfter) {
		t.Fatalf("report not_after = %v, want %v", report.NotAfter, newNotAfter)
	}
	if len(report.Domains) != 1 || report.Domains[0] != "renew.example.com" {
		t.Fatalf("report domains = %v", report.Domains)
	}
	rawReport := fmt.Sprintf("%+v", report)
	if strings.Contains(rawReport, "PRIVATE KEY") || strings.Contains(rawReport, "CERTNODE-SECRET") {
		t.Fatalf("report leaks material: %s", rawReport)
	}

	// The fake renewer received the resource rebuilt from the sealed material.
	if renewer.calls != 1 {
		t.Fatalf("renewer calls = %d, want 1", renewer.calls)
	}
	request := renewer.request
	if request.Capability.ChallengeMethod != challengeHTTP01 {
		t.Fatalf("capability challenge = %q", request.Capability.ChallengeMethod)
	}
	resource := request.Resource
	if len(resource.PrivateKey) == 0 || !bytes.Equal(resource.PrivateKey, fixture.oldKeyPEM) {
		t.Fatalf("resource private key was not read from the sealed material")
	}
	if !bytes.Equal(resource.Certificate, fixture.oldCertPEM) {
		t.Fatalf("resource certificate was not read from the sealed material")
	}
	if !bytes.Equal(resource.IssuerCertificate, fixture.issuerPEM) || !bytes.Equal(resource.CSR, fixture.csrPEM) {
		t.Fatalf("resource issuer/csr were not read from the sealed material")
	}
	if resource.CertURL != "https://acme.example/cert/old" || resource.PreferredChain != "ISRG Root X1" {
		t.Fatalf("resource stored fields = %+v", resource)
	}
	if resource.KeyType != certcrypto.EC256 {
		t.Fatalf("resource key type = %q", resource.KeyType)
	}

	// The renewed files are written atomically with the documented modes.
	certificateData, err := os.ReadFile(fixture.certPath)
	if err != nil {
		t.Fatalf("read renewed certificate: %v", err)
	}
	if !bytes.Equal(certificateData, newCertPEM) {
		t.Fatalf("renewed certificate file does not match the ACME result")
	}
	keyData, err := os.ReadFile(fixture.keyPath)
	if err != nil {
		t.Fatalf("read renewed key: %v", err)
	}
	if !bytes.Equal(keyData, newKeyPEM) {
		t.Fatalf("renewed key file does not match the ACME result")
	}
	certificateInfo, err := os.Stat(fixture.certPath)
	if err != nil {
		t.Fatalf("stat certificate: %v", err)
	}
	if mode := certificateInfo.Mode().Perm(); mode != 0o644 {
		t.Fatalf("certificate mode = %04o, want 0644", mode)
	}
	keyInfo, err := os.Stat(fixture.keyPath)
	if err != nil {
		t.Fatalf("stat key: %v", err)
	}
	if mode := keyInfo.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", mode)
	}
	directoryInfo, err := os.Stat(filepath.Dir(fixture.certPath))
	if err != nil {
		t.Fatalf("stat certificate directory: %v", err)
	}
	if mode := directoryInfo.Mode().Perm(); mode != 0o755 {
		t.Fatalf("directory mode = %04o, want 0755", mode)
	}
	entries, err := os.ReadDir(filepath.Dir(fixture.certPath))
	if err != nil {
		t.Fatalf("read certificate directory: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("renewal left a temporary file behind: %s", entry.Name())
		}
	}

	// The record carries the new fingerprint, status, expiry and files.
	view, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if view.Fingerprint != leafFingerprint(t, newCertPEM) {
		t.Fatalf("fingerprint = %q, want %q", view.Fingerprint, leafFingerprint(t, newCertPEM))
	}
	if view.Status != "success" || view.LastError != "" {
		t.Fatalf("status = %q last error = %q", view.Status, view.LastError)
	}
	if view.LastAttemptAt == nil || !view.LastAttemptAt.Equal(now) {
		t.Fatalf("last attempt = %v, want %v", view.LastAttemptAt, now)
	}
	if view.LegacyID == nil || *view.LegacyID != 321 {
		t.Fatalf("legacy id after renewal = %v", view.LegacyID)
	}
	if got := payloadString(view.Payload, "not_after"); got != newNotAfter.Format(time.RFC3339) {
		t.Fatalf("payload not_after = %q", got)
	}
	if got := payloadString(view.Payload, "cert_url"); got != result.CertURL {
		t.Fatalf("payload cert_url = %q", got)
	}
	if got := payloadString(view.Payload, "last_renewed_at"); got != now.Format(time.RFC3339) {
		t.Fatalf("payload last_renewed_at = %q", got)
	}
	var certFile, keyFile *certshard.CertFile
	for index := range view.Files {
		file := &view.Files[index]
		switch file.Kind {
		case certshard.FileKindCertificate:
			certFile = file
		case certshard.FileKindPrivateKey:
			keyFile = file
		}
	}
	if certFile == nil || certFile.SHA256 != sha256Hex(newCertPEM) || certFile.Size != int64(len(newCertPEM)) {
		t.Fatalf("certificate file metadata = %+v", certFile)
	}
	if keyFile == nil || keyFile.SHA256 != sha256Hex(newKeyPEM) || keyFile.Size != int64(len(newKeyPEM)) {
		t.Fatalf("key file metadata = %+v", keyFile)
	}

	material, err := node.Store().GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if !bytes.Equal(material.PrivateKey, newKeyPEM) || !bytes.Equal(material.Certificate, newCertPEM) {
		t.Fatalf("material was not re-sealed with the renewed certificate")
	}
	if !bytes.Equal(material.IssuerCertificate, result.IssuerCertificate) || !bytes.Equal(material.CSR, result.CSR) {
		t.Fatalf("material issuer/csr were not updated")
	}
	if material.Domain != "renew.example.com" {
		t.Fatalf("material domain = %q", material.Domain)
	}

	// No plaintext key bytes reach the database file or its WAL sidecar.
	if err := node.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, path := range []string{node.Path(), node.Path() + "-wal"} {
		assertFileLacks(t, path, "CERTNODE-SECRET-NEW")
		assertFileLacks(t, path, "CERTNODE-SECRET-OLD")
	}
}

func TestRenewalRunSkipsWhenNotDue(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	fixture := seedRenewalFixture(t, node, testUIDA, nil, now.Add(100*24*time.Hour))
	before, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	result, _, _ := renewedLegoResult(t, now, now.Add(200*24*time.Hour))
	renewer := &fakeRenewer{result: result}

	report, err := node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{RenewBeforeDays: 30},
		now:        now,
	}, renewer)
	if err != nil {
		t.Fatalf("RenewalRunWith: %v", err)
	}
	if !report.OK || report.Renewed {
		t.Fatalf("report = %+v, want ok and not renewed", report)
	}
	if !strings.Contains(report.Reason, "not due") {
		t.Fatalf("reason = %q", report.Reason)
	}
	if report.NotAfter == nil || !report.NotAfter.Equal(fixture.notAfter) {
		t.Fatalf("report not_after = %v, want the current expiry", report.NotAfter)
	}
	if renewer.calls != 0 {
		t.Fatalf("renewer was called for a not-due certificate")
	}
	after, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get after: %v", err)
	}
	if after.Version != before.Version || after.Status != before.Status {
		t.Fatalf("not-due action modified the record")
	}
	if _, err := os.Stat(fixture.certPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("not-due action wrote files")
	}

	// force=true bypasses the threshold.
	report, err = node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true, RenewBeforeDays: 30},
		now:        now,
	}, renewer)
	if err != nil {
		t.Fatalf("forced RenewalRunWith: %v", err)
	}
	if !report.Renewed || renewer.calls != 1 {
		t.Fatalf("forced report = %+v calls = %d", report, renewer.calls)
	}
}

func TestRenewalRunResolvesLegacyIDAndFilename(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	seedRenewalFixture(t, node, testUIDB, legacyIDPointer(777), now.Add(5*24*time.Hour))

	for _, params := range []RenewalRunParams{
		{LegacyID: legacyIDPointer(777)},
		{Filename: "renew.example.com.conf"},
	} {
		params.Capability = validCapability(t)
		params.Options = RenewalRunOptions{Force: true}
		params.now = now
		result, _, _ := renewedLegoResult(t, now, now.Add(60*24*time.Hour))
		report, err := node.RenewalRunWith(ctx, params, &fakeRenewer{result: result})
		if err != nil {
			t.Fatalf("RenewalRunWith(%+v): %v", params, err)
		}
		if !report.Renewed || report.UID != testUIDB {
			t.Fatalf("report = %+v", report)
		}
		if params.LegacyID != nil && (report.LegacyID == nil || *report.LegacyID != 777) {
			t.Fatalf("report legacy id = %v", report.LegacyID)
		}
	}
}

func TestRenewalRunRefusesMissingMaterial(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	record := sampleSeedCert(testUIDA, "renew.example.com")
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	renewer := &fakeRenewer{}
	_, err := node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true},
		now:        testNow(),
	}, renewer)
	if err == nil || !strings.Contains(err.Error(), "seed the material before renewal") {
		t.Fatalf("error = %v, want a missing material error", err)
	}
	if renewer.calls != 0 {
		t.Fatalf("renewer was called without material")
	}
}

func TestRenewalRunRefusesWithoutSealer(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", nil)
	record := sampleSeedCert(testUIDA, "renew.example.com")
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	renewer := &fakeRenewer{}
	_, err := node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true},
		now:        testNow(),
	}, renewer)
	if err == nil || !strings.Contains(err.Error(), "sealing key") {
		t.Fatalf("error = %v, want a sealing key error", err)
	}
	if renewer.calls != 0 {
		t.Fatalf("renewer was called without a sealer")
	}
}

func TestRenewalRunRecordsRenewerFailure(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	seedRenewalFixture(t, node, testUIDA, nil, now.Add(5*24*time.Hour))
	renewer := &fakeRenewer{err: errors.New("ACME renewal failed: badNonce")}

	_, err := node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true},
		now:        now,
	}, renewer)
	if err == nil || !strings.Contains(err.Error(), "badNonce") {
		t.Fatalf("error = %v", err)
	}
	view, getErr := node.Get(ctx, GetQuery{UID: testUIDA})
	if getErr != nil {
		t.Fatalf("Get: %v", getErr)
	}
	if view.Status != "failure" {
		t.Fatalf("status = %q, want failure", view.Status)
	}
	if !strings.Contains(view.LastError, "badNonce") {
		t.Fatalf("last_error = %q", view.LastError)
	}
	if view.LastAttemptAt == nil || !view.LastAttemptAt.Equal(now) {
		t.Fatalf("last attempt = %v", view.LastAttemptAt)
	}
}

func TestRenewalRunFileWriteFailureLeavesFilesAndRecordsFailure(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	fixture := seedRenewalFixture(t, node, testUIDA, nil, now.Add(5*24*time.Hour))

	// The key directory cannot be created because a regular file occupies its
	// place. Staging the certificate must not leave a partial target file.
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	blockedKeyPath := filepath.Join(blocked, "private.key")
	record, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	record.Cert.SSLCertificateKeyPath = blockedKeyPath
	record.Files = []certshard.CertFile{
		{Kind: certshard.FileKindCertificate, Path: fixture.certPath},
		{Kind: certshard.FileKindPrivateKey, Path: blockedKeyPath},
	}
	if _, err := node.store.Update(ctx, record.Cert); err != nil {
		t.Fatalf("Update: %v", err)
	}

	result, _, _ := renewedLegoResult(t, now, now.Add(60*24*time.Hour))
	_, err = node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true},
		now:        now,
	}, &fakeRenewer{result: result})
	if err == nil || !strings.Contains(err.Error(), "private key path") {
		t.Fatalf("error = %v, want a private key path error", err)
	}
	if _, statErr := os.Stat(fixture.certPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a failed renewal left a certificate file behind")
	}
	entries, readErr := os.ReadDir(filepath.Dir(fixture.certPath))
	if readErr == nil {
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".tmp") {
				t.Fatalf("failed renewal left a temporary file behind: %s", entry.Name())
			}
		}
	}
	view, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get after failure: %v", err)
	}
	if view.Status != "failure" || view.LastError == "" {
		t.Fatalf("record after file failure = status %q error %q", view.Status, view.LastError)
	}
	material, err := node.Store().GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if !bytes.Equal(material.PrivateKey, fixture.oldKeyPEM) {
		t.Fatalf("failed renewal replaced the sealed material")
	}
}

func TestRenewalRunRefusesDirectoryTargetsBeforeWriting(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	fixture := seedRenewalFixture(t, node, testUIDA, nil, now.Add(5*24*time.Hour))

	// A directory in place of the certificate target must be rejected before
	// either file is staged, so the key target is never created.
	if err := os.MkdirAll(fixture.certPath, 0o755); err != nil {
		t.Fatalf("create directory target: %v", err)
	}
	result, _, _ := renewedLegoResult(t, now, now.Add(60*24*time.Hour))
	_, err := node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true},
		now:        now,
	}, &fakeRenewer{result: result})
	if err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("error = %v, want a directory target error", err)
	}
	if _, statErr := os.Stat(fixture.keyPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a rejected renewal wrote the private key file")
	}
	view, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get after failure: %v", err)
	}
	if view.Status != "failure" {
		t.Fatalf("status after directory failure = %q", view.Status)
	}
}

func TestRenewalRunRefusesMissingRecordedPaths(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	fixture := seedRenewalFixture(t, node, testUIDA, nil, now.Add(5*24*time.Hour))
	record, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	record.Cert.SSLCertificatePath = ""
	record.Cert.SSLCertificateKeyPath = ""
	record.Cert.Files = []certshard.CertFile{}
	if _, err := node.store.Update(ctx, record.Cert); err != nil {
		t.Fatalf("Update: %v", err)
	}
	result, _, _ := renewedLegoResult(t, now, now.Add(60*24*time.Hour))
	_, err = node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: validCapability(t),
		Options:    RenewalRunOptions{Force: true},
		now:        now,
	}, &fakeRenewer{result: result})
	if err == nil || !strings.Contains(err.Error(), "certificate path is not recorded") {
		t.Fatalf("error = %v, want a missing path error", err)
	}
	if _, statErr := os.Stat(fixture.certPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing-path renewal wrote files")
	}
}

func TestRenewalRunRejectsInvalidCapabilityBeforeTouchingRecord(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	seedRenewalFixture(t, node, testUIDA, nil, now.Add(5*24*time.Hour))
	before, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	capability := validCapability(t)
	capability.AccountKeyPEM = ""
	renewer := &fakeRenewer{}
	_, err = node.RenewalRunWith(ctx, RenewalRunParams{
		UID:        testUIDA,
		Capability: capability,
		Options:    RenewalRunOptions{Force: true},
		now:        now,
	}, renewer)
	if err == nil || !strings.Contains(err.Error(), "account_key_pem is required") {
		t.Fatalf("error = %v", err)
	}
	if renewer.calls != 0 {
		t.Fatalf("renewer was called with an invalid capability")
	}
	after, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get after: %v", err)
	}
	if after.Version != before.Version || after.Status != before.Status {
		t.Fatalf("invalid capability modified the record")
	}
}

func TestParseRenewalRunParams(t *testing.T) {
	params := testRenewalParams(t, map[string]any{
		"uid":       testUIDA,
		"legacy_id": float64(42),
		"now":       "2026-03-04T05:06:07Z",
		"options":   map[string]any{"force": true, "renew_before_days": float64(45)},
		"capability": map[string]any{
			"account_key_pem": newAccountKeyPEM(t),
			"registration":    testRegistration,
		},
	})
	if params.UID != testUIDA || params.LegacyID == nil || *params.LegacyID != 42 {
		t.Fatalf("params = %+v", params)
	}
	if !params.Options.Force || params.Options.RenewBeforeDays != 45 {
		t.Fatalf("options = %+v", params.Options)
	}
	if !params.now.Equal(testNow()) {
		t.Fatalf("now = %v", params.now)
	}
	if _, err := ParseRenewalRunParams(map[string]any{"legacy_id": float64(-1)}); err == nil {
		t.Fatalf("negative legacy id did not fail")
	}
	if _, err := ParseRenewalRunParams(map[string]any{"now": "yesterday"}); err == nil {
		t.Fatalf("invalid now did not fail")
	}
}

func TestNormalizedRenewBeforeDays(t *testing.T) {
	if got := normalizedRenewBeforeDays(0); got != DefaultRenewBeforeDays {
		t.Fatalf("default days = %d", got)
	}
	if got := normalizedRenewBeforeDays(-5); got != DefaultRenewBeforeDays {
		t.Fatalf("negative days = %d", got)
	}
	if got := normalizedRenewBeforeDays(500); got != MaxRenewBeforeDays {
		t.Fatalf("clamped days = %d", got)
	}
	if got := normalizedRenewBeforeDays(10); got != 10 {
		t.Fatalf("explicit days = %d", got)
	}
	now := testNow()
	if renewalDue(now.Add(10*24*time.Hour), now, 30) != true {
		t.Fatalf("10-day certificate should be due with a 30-day threshold")
	}
	if renewalDue(now.Add(40*24*time.Hour), now, 30) != false {
		t.Fatalf("40-day certificate should not be due with a 30-day threshold")
	}
}
