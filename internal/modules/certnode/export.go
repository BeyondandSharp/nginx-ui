package certnode

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ExportQuery selects one certificate record for certs.export.
type ExportQuery struct {
	// UID is the external identity and wins over LegacyID.
	UID string `json:"uid,omitempty"`
	// LegacyID selects the record by its transitional controller id.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// IncludeKey requests the private key PEM in addition to the certificate.
	IncludeKey bool `json:"include_key,omitempty"`
}

// ExportResult is the certs.export response. CertificatePEM and KeyPEM are the
// exact contents of the files recorded on the node; they are never read from
// the sealed material.
type ExportResult struct {
	OK             bool   `json:"ok"`
	UID            string `json:"uid"`
	CertificatePEM string `json:"certificate_pem"`
	KeyPEM         string `json:"key_pem,omitempty"`
}

// Export reads the certificate PEM recorded on one node record and, when
// requested, its recorded private key PEM. The controller download route needs
// the PEM form of the files the node already holds, so this action reads
// ssl_certificate_path and ssl_certificate_key_path directly: the paths come
// from the record and the resulting bytes are the file contents, not sealed
// material and not a generated fallback.
//
// A record that does not exist reports certshard.ErrNotFound. A missing or
// unreadable file is an error naming the recorded path, so the caller can tell
// a missing record from a missing file.
func (n *Node) Export(ctx context.Context, query ExportQuery) (ExportResult, error) {
	if query.LegacyID != nil && *query.LegacyID <= 0 {
		return ExportResult{}, fmt.Errorf("params.legacy_id must be greater than zero: %d", *query.LegacyID)
	}
	uid := strings.TrimSpace(query.UID)
	if uid == "" && query.LegacyID == nil {
		return ExportResult{}, errors.New("params.uid or params.legacy_id is required")
	}

	record, err := n.Get(ctx, GetQuery{UID: uid, LegacyID: query.LegacyID})
	if err != nil {
		return ExportResult{}, err
	}

	result := ExportResult{OK: true, UID: record.UID}
	certPEM, err := exportedCertificatePEM(record.SSLCertificatePath)
	if err != nil {
		return ExportResult{}, err
	}
	result.CertificatePEM = string(certPEM)
	if !query.IncludeKey {
		return result, nil
	}
	keyPEM, err := exportedPrivateKeyPEM(record.SSLCertificateKeyPath)
	if err != nil {
		return ExportResult{}, err
	}
	result.KeyPEM = string(keyPEM)
	return result, nil
}

// readRecordedPEM reads one certificate file recorded on the node. The path is
// opaque data owned by the record, so it is read as recorded: the shard never
// opens a certificate file and the module never joins it with another path.
func readRecordedPEM(path, field string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("%s is not recorded on the certificate", field)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read recorded %s %q: %w", field, path, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("recorded %s %q is empty", field, path)
	}
	return data, nil
}

// exportedCertificatePEM reads and validates the leaf certificate file.
func exportedCertificatePEM(path string) ([]byte, error) {
	data, err := readRecordedPEM(path, "ssl_certificate_path")
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("recorded ssl_certificate_path %q has no PEM block", path)
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return nil, fmt.Errorf("recorded ssl_certificate_path %q is not a valid certificate: %w", path, err)
	}
	return data, nil
}

// exportedPrivateKeyPEM reads and validates the private key file.
func exportedPrivateKeyPEM(path string) ([]byte, error) {
	data, err := readRecordedPEM(path, "ssl_certificate_key_path")
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("recorded ssl_certificate_key_path %q has no PEM block", path)
	}
	if !isPrivateKeyDER(block.Bytes) {
		return nil, fmt.Errorf("recorded ssl_certificate_key_path %q is not a valid private key", path)
	}
	return data, nil
}

// isPrivateKeyDER reports whether der decodes as any private key encoding the
// certificate resource may store (PKCS#1, SEC1 or PKCS#8).
func isPrivateKeyDER(der []byte) bool {
	if _, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return true
	}
	if _, err := x509.ParseECPrivateKey(der); err == nil {
		return true
	}
	_, err := x509.ParsePKCS8PrivateKey(der)
	return err == nil
}
