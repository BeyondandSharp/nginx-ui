package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type certSyncListTestResponse struct {
	Records   []certSyncRecord `json:"records"`
	Truncated bool             `json:"truncated"`
}

func certSyncList(t *testing.T, s *server) (certSyncListTestResponse, string) {
	t.Helper()
	recorder := doHandler(s.handleCertSyncList, http.MethodGet, "/api/cert_sync", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/cert_sync = %d: %s", recorder.Code, recorder.Body.String())
	}
	var body certSyncListTestResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode cert sync list: %v", err)
	}
	return body, recorder.Body.String()
}

// TestCertSyncListHashes checks the read-only certificate listing: digests,
// sizes, mtimes, existence flags and the refusal to read outside confDir or
// over the size cap.
func TestCertSyncListHashes(t *testing.T) {
	s, confDir := newTestServer(t)
	sslDir := filepath.Join(confDir, "ssl", "example.com_EC256")
	certPath := filepath.Join(sslDir, "fullchain.cer")
	keyPath := filepath.Join(sslDir, "private.key")
	certContent := "-----BEGIN CERTIFICATE-----\nCERTDATA\n-----END CERTIFICATE-----\n"
	keyContent := "-----BEGIN PRIVATE KEY-----\nSECRETKEYMATERIAL\n-----END PRIVATE KEY-----\n"
	writeTestFile(t, certPath, certContent, 0o644)
	writeTestFile(t, keyPath, keyContent, 0o600)

	missingCert := filepath.Join(sslDir, "missing.cer")
	missingKey := filepath.Join(sslDir, "missing.key")
	outsideDir := t.TempDir()
	outsideCert := filepath.Join(outsideDir, "outside.cer")
	writeTestFile(t, outsideCert, "outside\n", 0o644)

	bigCert := filepath.Join(sslDir, "big.cer")
	bigFile, err := os.Create(bigCert)
	if err != nil {
		t.Fatalf("create big cert: %v", err)
	}
	if err := bigFile.Truncate(certSyncHashLimit + 1); err != nil {
		t.Fatalf("truncate big cert: %v", err)
	}
	if err := bigFile.Close(); err != nil {
		t.Fatalf("close big cert: %v", err)
	}

	s.certs = &certStore{
		path:   filepath.Join(s.cfg.DataDir, "agent-certs.json"),
		nextID: 5,
		records: []certRecord{
			{ID: 1, Name: "example.com", KeyType: "EC256", CertPath: certPath, KeyPath: keyPath},
			{ID: 2, Name: "missing.example", KeyType: "RSA2048", CertPath: missingCert, KeyPath: missingKey},
			{ID: 3, Name: "outside.example", KeyType: "EC256", CertPath: outsideCert, KeyPath: outsideCert},
			{ID: 4, Name: "big.example", KeyType: "RSA4096", CertPath: bigCert, KeyPath: bigCert},
		},
	}

	body, raw := certSyncList(t, s)
	if len(body.Records) != 4 {
		t.Fatalf("records = %d, want 4", len(body.Records))
	}

	certSum := sha256.Sum256([]byte(certContent))
	keySum := sha256.Sum256([]byte(keyContent))
	example := body.Records[0]
	if example.CertSHA256 != hex.EncodeToString(certSum[:]) {
		t.Fatalf("cert sha256 = %q", example.CertSHA256)
	}
	if example.KeySHA256 != hex.EncodeToString(keySum[:]) {
		t.Fatalf("key sha256 = %q", example.KeySHA256)
	}
	if !example.CertExists || !example.KeyExists {
		t.Fatalf("exists flags = %+v", example)
	}
	if example.CertSize != int64(len(certContent)) || example.KeySize != int64(len(keyContent)) {
		t.Fatalf("sizes = %d/%d", example.CertSize, example.KeySize)
	}
	if example.CertMTime == 0 || example.KeyMTime == 0 {
		t.Fatalf("mtimes = %d/%d", example.CertMTime, example.KeyMTime)
	}
	if example.SSLCertificatePath != certPath || example.SSLCertificateKeyPath != keyPath {
		t.Fatalf("paths = %q/%q", example.SSLCertificatePath, example.SSLCertificateKeyPath)
	}

	if missing := body.Records[1]; missing.CertExists || missing.KeyExists ||
		missing.CertSHA256 != "" || missing.KeySHA256 != "" {
		t.Fatalf("missing record = %+v", missing)
	}
	if outside := body.Records[2]; outside.CertExists || outside.KeyExists ||
		outside.CertSHA256 != "" || outside.KeySHA256 != "" {
		t.Fatalf("outside record = %+v", outside)
	}
	if big := body.Records[3]; big.CertExists || big.KeyExists || big.CertSHA256 != "" {
		t.Fatalf("oversized record = %+v", big)
	} else if big.CertSize != certSyncHashLimit+1 {
		t.Fatalf("oversized record size = %d", big.CertSize)
	}

	// The response is metadata only: no PEM block, no key material.
	for _, secret := range []string{"BEGIN PRIVATE KEY", "SECRETKEYMATERIAL", "CERTDATA"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("GET /api/cert_sync leaked %q: %s", secret, raw)
		}
	}
}

// TestCertSyncListTruncates checks the 512 record cap marker.
func TestCertSyncListTruncates(t *testing.T) {
	s, _ := newTestServer(t)
	records := make([]certRecord, 0, certSyncMaxRecords+1)
	for i := 0; i < certSyncMaxRecords+1; i++ {
		records = append(records, certRecord{
			ID:       uint64(i + 1),
			Name:     "example.com",
			KeyType:  "EC256",
			CertPath: filepath.Join(s.nginx.confDir(), "ssl", "missing.cer"),
			KeyPath:  filepath.Join(s.nginx.confDir(), "ssl", "missing.key"),
		})
	}
	s.certs = &certStore{records: records}
	body, _ := certSyncList(t, s)
	if len(body.Records) != certSyncMaxRecords {
		t.Fatalf("records = %d, want %d", len(body.Records), certSyncMaxRecords)
	}
	if !body.Truncated {
		t.Fatalf("truncated = false, want true")
	}
}

// TestCertSyncListEmptyIsArray keeps the JSON shape stable for the controller:
// no records must serialize as [] and not null.
func TestCertSyncListEmptyIsArray(t *testing.T) {
	s, _ := newTestServer(t)
	recorder := doHandler(s.handleCertSyncList, http.MethodGet, "/api/cert_sync", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/cert_sync = %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), `"records":[]`) {
		t.Fatalf("empty response = %s", recorder.Body.String())
	}
}
