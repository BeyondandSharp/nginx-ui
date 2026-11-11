package certnode

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// newExportTestPair returns a self-signed certificate and its PKCS#8 private
// key. The download route serves the PEM files the node recorded, so the tests
// write the pair to real files instead of seeding sealed material.
func newExportTestPair(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "export.example.com"},
		DNSNames:     []string{"export.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

// writeExportFiles writes a certificate and key pair into a temporary directory
// and returns their paths.
func writeExportFiles(t *testing.T) (string, string, []byte, []byte) {
	t.Helper()
	dir := t.TempDir()
	certPEM, keyPEM := newExportTestPair(t)
	certPath := filepath.Join(dir, "example.pem")
	keyPath := filepath.Join(dir, "example.key")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath, certPEM, keyPEM
}

// seedExportRecord seeds one record whose certificate and key files are the
// given paths. The record carries the transitional legacy id 41.
func seedExportRecord(t *testing.T, node *Node, certPath, keyPath string) {
	t.Helper()
	record := sampleSeedCert(testUIDA, "export.example.com")
	record.SSLCertificatePath = certPath
	record.SSLCertificateKeyPath = keyPath
	legacyID := int64(41)
	record.LegacyID = &legacyID
	if _, err := node.Seed(context.Background(), SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
}

// TestExportReadsRecordedPEMs proves the action returns the file contents and
// that both lookup keys address the same record.
func TestExportReadsRecordedPEMs(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	certPath, keyPath, certPEM, keyPEM := writeExportFiles(t)
	seedExportRecord(t, node, certPath, keyPath)
	ctx := context.Background()

	result, err := node.Export(ctx, ExportQuery{UID: testUIDA, IncludeKey: true})
	if err != nil {
		t.Fatalf("Export by uid: %v", err)
	}
	if !result.OK || result.UID != testUIDA {
		t.Fatalf("result = %+v, want uid %s", result, testUIDA)
	}
	if result.CertificatePEM != string(certPEM) {
		t.Fatal("certificate PEM does not match the recorded file")
	}
	if result.KeyPEM != string(keyPEM) {
		t.Fatal("private key PEM does not match the recorded file")
	}

	legacyID := int64(41)
	byLegacy, err := node.Export(ctx, ExportQuery{LegacyID: &legacyID, IncludeKey: true})
	if err != nil {
		t.Fatalf("Export by legacy id: %v", err)
	}
	if byLegacy.UID != testUIDA || byLegacy.CertificatePEM != string(certPEM) || byLegacy.KeyPEM != string(keyPEM) {
		t.Fatalf("legacy export = %+v, want the same record", byLegacy)
	}
}

// TestExportCertificateOnly proves include_key=false returns no key material,
// even when the recorded key file is missing.
func TestExportCertificateOnly(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	certPath, keyPath, certPEM, _ := writeExportFiles(t)
	seedExportRecord(t, node, certPath, keyPath)

	result, err := node.Export(context.Background(), ExportQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if result.CertificatePEM != string(certPEM) {
		t.Fatal("certificate PEM does not match the recorded file")
	}
	if result.KeyPEM != "" {
		t.Fatalf("key PEM = %q, want it omitted without include_key", result.KeyPEM)
	}
}

// TestExportMissingFile proves a missing or invalid file is a clear error
// instead of a silent fallback to the sealed material.
func TestExportMissingFile(t *testing.T) {
	ctx := context.Background()

	t.Run("certificate file", func(t *testing.T) {
		node, _ := openTestNode(t, "7", fixedSealer(t))
		missingCert := filepath.Join(t.TempDir(), "missing.pem")
		_, keyPath, _, _ := writeExportFiles(t)
		seedExportRecord(t, node, missingCert, keyPath)

		_, err := node.Export(ctx, ExportQuery{UID: testUIDA, IncludeKey: true})
		if err == nil {
			t.Fatal("Export succeeded without the recorded certificate file")
		}
		if !strings.Contains(err.Error(), missingCert) {
			t.Fatalf("error = %q, want it to name %q", err, missingCert)
		}
	})

	t.Run("key file", func(t *testing.T) {
		node, _ := openTestNode(t, "7", fixedSealer(t))
		certPath, _, _, _ := writeExportFiles(t)
		missingKey := filepath.Join(t.TempDir(), "missing.key")
		seedExportRecord(t, node, certPath, missingKey)

		if _, err := node.Export(ctx, ExportQuery{UID: testUIDA, IncludeKey: true}); err == nil || !strings.Contains(err.Error(), missingKey) {
			t.Fatalf("key export error = %v, want it to name %q", err, missingKey)
		}
		// The certificate download does not need the key file.
		result, err := node.Export(ctx, ExportQuery{UID: testUIDA})
		if err != nil {
			t.Fatalf("certificate export with a missing key file: %v", err)
		}
		if result.KeyPEM != "" {
			t.Fatalf("key PEM = %q, want it omitted", result.KeyPEM)
		}
	})

	t.Run("invalid file content", func(t *testing.T) {
		node, _ := openTestNode(t, "7", fixedSealer(t))
		badCert := filepath.Join(t.TempDir(), "bad.pem")
		if err := os.WriteFile(badCert, []byte("not a pem file"), 0o644); err != nil {
			t.Fatalf("write invalid certificate: %v", err)
		}
		seedExportRecord(t, node, badCert, badCert)

		if _, err := node.Export(ctx, ExportQuery{UID: testUIDA, IncludeKey: true}); err == nil || !strings.Contains(err.Error(), "no PEM block") {
			t.Fatalf("invalid file error = %v, want a PEM error", err)
		}
	})
}

// TestExportMissingRecord proves a lookup failure is the shard not-found
// sentinel, not a file error.
func TestExportMissingRecord(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	certPath, keyPath, _, _ := writeExportFiles(t)
	seedExportRecord(t, node, certPath, keyPath)
	ctx := context.Background()

	if _, err := node.Export(ctx, ExportQuery{UID: testUIDC}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("missing uid error = %v, want ErrNotFound", err)
	}
	unknown := int64(999)
	if _, err := node.Export(ctx, ExportQuery{LegacyID: &unknown}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("missing legacy id error = %v, want ErrNotFound", err)
	}
}

// TestExportRejectsInvalidQuery proves the action validates its parameters.
func TestExportRejectsInvalidQuery(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()

	zero := int64(0)
	if _, err := node.Export(ctx, ExportQuery{LegacyID: &zero}); err == nil || !strings.Contains(err.Error(), "greater than zero") {
		t.Fatalf("zero legacy id error = %v", err)
	}
	negative := int64(-1)
	if _, err := node.Export(ctx, ExportQuery{LegacyID: &negative}); err == nil || !strings.Contains(err.Error(), "greater than zero") {
		t.Fatalf("negative legacy id error = %v", err)
	}
	if _, err := node.Export(ctx, ExportQuery{}); err == nil || !strings.Contains(err.Error(), "params.uid or params.legacy_id") {
		t.Fatalf("empty query error = %v", err)
	}
}
