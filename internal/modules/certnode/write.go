package certnode

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/go-acme/lego/v5/certcrypto"
)

// certificatePair is a validated PEM certificate and private key pair supplied
// to certs.create or certs.update. The bytes are the exact PEM input; the leaf
// is the parsed certificate used for the fingerprint and the key match check.
type certificatePair struct {
	certificatePEM []byte
	keyPEM         []byte
	leaf           *x509.Certificate
}

// parseCertificatePair validates the optional PEM pair of a write action. Both
// values must be supplied together or not at all. The certificate is parsed as
// x509, the private key is parsed with the same lego helper the renewal path
// uses, and the two public keys must match, so a node never writes a
// certificate whose key does not belong to it.
func parseCertificatePair(certificatePEM, keyPEM string) (*certificatePair, error) {
	certificateText := strings.TrimSpace(certificatePEM)
	keyText := strings.TrimSpace(keyPEM)
	switch {
	case certificateText == "" && keyText == "":
		return nil, nil
	case certificateText == "" || keyText == "":
		return nil, errors.New("certificate_pem and key_pem must be supplied together")
	}
	block, _ := pem.Decode([]byte(certificatePEM))
	if block == nil {
		return nil, errors.New("certificate_pem has no PEM block")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("certificate_pem is not a valid certificate: %w", err)
	}
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(keyPEM))
	if err != nil {
		return nil, fmt.Errorf("key_pem is not a valid private key: %w", err)
	}
	certificateKey, err := x509.MarshalPKIXPublicKey(leaf.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("read certificate public key: %w", err)
	}
	privateKey, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return nil, fmt.Errorf("read private key public key: %w", err)
	}
	if !bytes.Equal(certificateKey, privateKey) {
		return nil, errors.New("certificate_pem and key_pem do not match")
	}
	return &certificatePair{certificatePEM: []byte(certificatePEM), keyPEM: []byte(keyPEM), leaf: leaf}, nil
}

// writeCertificatePair writes a validated PEM pair to its configured paths.
// Both targets must live below one of allowedRoots: the roots are resolved
// through the existing symlinks, so a link that escapes a root is rejected
// before any byte is written. The certificate is written with mode 0644, the
// private key with mode 0600, and the target directory with mode 0755. Both
// files are staged as exclusive temporary files next to their targets and only
// then renamed, so a half-written file is never visible under the final name.
func writeCertificatePair(certificatePath, keyPath string, pair *certificatePair, allowedRoots []string) error {
	if pair == nil {
		return nil
	}
	if len(pair.certificatePEM) == 0 {
		return errors.New("certificate_pem is empty")
	}
	if len(pair.keyPEM) == 0 {
		return errors.New("key_pem is empty")
	}
	certificateTarget, err := checkedWriteTarget(certificatePath, "ssl_certificate_path", allowedRoots)
	if err != nil {
		return err
	}
	keyTarget, err := checkedWriteTarget(keyPath, "ssl_certificate_key_path", allowedRoots)
	if err != nil {
		return err
	}
	return writeAtomicPair(certificateTarget, keyTarget, pair.certificatePEM, pair.keyPEM)
}

// checkedWriteTarget resolves one write target and enforces the allowed roots.
// An empty root list rejects the write instead of guessing a safe directory.
func checkedWriteTarget(path, field string, allowedRoots []string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	roots := normalizeAllowedRoots(allowedRoots)
	if len(roots) == 0 {
		return "", fmt.Errorf("allowed_roots is required to write %s", field)
	}
	target := cleanRecordedPath(path)
	if !pathWithinAnyRoot(target, roots) {
		return "", fmt.Errorf("%s %q is not under an allowed root", field, path)
	}
	return target, nil
}

// writeAtomicPair stages both PEMs next to their targets and renames them into
// place. Nothing is renamed until both files are completely staged.
func writeAtomicPair(certificatePath, keyPath string, certificatePEM, keyPEM []byte) error {
	if err := ensureReplaceableFile(certificatePath); err != nil {
		return fmt.Errorf("certificate path %s: %w", certificatePath, err)
	}
	if err := ensureReplaceableFile(keyPath); err != nil {
		return fmt.Errorf("private key path %s: %w", keyPath, err)
	}
	certificateTemp, err := stageFile(certificatePath, certificatePEM, certificateFileMode)
	if err != nil {
		return fmt.Errorf("stage certificate %s: %w", certificatePath, err)
	}
	defer removeStaged(certificateTemp)
	keyTemp, err := stageFile(keyPath, keyPEM, privateKeyFileMode)
	if err != nil {
		return fmt.Errorf("stage private key %s: %w", keyPath, err)
	}
	defer removeStaged(keyTemp)
	if err := os.Rename(certificateTemp, certificatePath); err != nil {
		return fmt.Errorf("replace certificate file %s: %w", certificatePath, err)
	}
	certificateTemp = ""
	if err := os.Rename(keyTemp, keyPath); err != nil {
		return fmt.Errorf("replace private key file %s: %w", keyPath, err)
	}
	keyTemp = ""
	return nil
}

// certificateWriteFiles returns the record file set with fresh certificate and
// private key metadata. Entries of the same kind that point at a superseded
// path are dropped so the record only tracks the files it now describes. Other
// file kinds are preserved.
func certificateWriteFiles(base []certshard.CertFile, certificatePath, keyPath string, certificatePEM, keyPEM []byte, now time.Time) []certshard.CertFile {
	updatedAt := now.UTC()
	out := make([]certshard.CertFile, 0, len(base)+2)
	certificateSeen := false
	keySeen := false
	for _, file := range base {
		switch {
		case file.Kind == certshard.FileKindCertificate && file.Path == certificatePath:
			file.SHA256 = sha256Hex(certificatePEM)
			file.Size = int64(len(certificatePEM))
			file.UpdatedAt = timePointer(updatedAt)
			certificateSeen = true
		case file.Kind == certshard.FileKindPrivateKey && file.Path == keyPath:
			file.SHA256 = sha256Hex(keyPEM)
			file.Size = int64(len(keyPEM))
			file.UpdatedAt = timePointer(updatedAt)
			keySeen = true
		case file.Kind == certshard.FileKindCertificate || file.Kind == certshard.FileKindPrivateKey:
			// The record now points at another path for this kind.
			continue
		}
		out = append(out, file)
	}
	if !certificateSeen {
		out = append(out, certshard.CertFile{
			Kind:      certshard.FileKindCertificate,
			Path:      certificatePath,
			SHA256:    sha256Hex(certificatePEM),
			Size:      int64(len(certificatePEM)),
			UpdatedAt: timePointer(updatedAt),
		})
	}
	if !keySeen {
		out = append(out, certshard.CertFile{
			Kind:      certshard.FileKindPrivateKey,
			Path:      keyPath,
			SHA256:    sha256Hex(keyPEM),
			Size:      int64(len(keyPEM)),
			UpdatedAt: timePointer(updatedAt),
		})
	}
	return out
}

// certificateFilesFromSeed converts the seed file metadata of a create request
// into the shard file set. It returns nil for an empty slice so a create
// without files stores no file rows.
func certificateFilesFromSeed(files []SeedFile) []certshard.CertFile {
	if len(files) == 0 {
		return nil
	}
	out := make([]certshard.CertFile, 0, len(files))
	for _, file := range files {
		out = append(out, certshard.CertFile{
			Kind:      file.Kind,
			Path:      file.Path,
			SHA256:    file.SHA256,
			Size:      file.Size,
			UpdatedAt: file.UpdatedAt,
		})
	}
	return out
}

// rejectWriteMaterial rejects certificate material on the create and update
// actions: material is written only through certs.seed in this stage, so a
// caller must not believe the record carried it to the node.
func rejectWriteMaterial(material *SeedMaterial, action string) error {
	if material == nil || material.Empty() {
		return nil
	}
	return fmt.Errorf("record.material is not supported by %s; use certs.seed to store certificate material", action)
}

// applyCertificateRecord applies a full-field metadata update to a stored
// record. The record is authoritative for every field of the certificate
// resource that the HTTP add/modify routes can change; the issue status,
// fingerprint and material stay node-owned. Application identity (uid) and the
// node legacy id are never taken from the request.
func applyCertificateRecord(current certshard.Cert, record SeedCertificate) (certshard.Cert, error) {
	updated := current
	updated.Name = record.Name
	updated.Filename = record.Filename
	updated.SSLCertificatePath = strings.TrimSpace(record.SSLCertificatePath)
	updated.SSLCertificateKeyPath = strings.TrimSpace(record.SSLCertificateKeyPath)
	updated.Domains = record.Domains
	updated.AutoCert = record.AutoCert
	updated.ChallengeMethod = record.ChallengeMethod
	updated.Profile = record.Profile
	updated.KeyType = record.KeyType
	updated.IssueNodeID = record.IssueNodeID
	updated.SyncNodeIDs = record.SyncNodeIDs
	payload, err := updatedCertificatePayload(current.Payload, record.Payload)
	if err != nil {
		return certshard.Cert{}, err
	}
	updated.Payload = payload
	return updated, nil
}

// certificateBooleanPayloadKeys are the boolean certificate flags that live in
// the payload because the shard has no column for them. They mirror the
// controller model fields so an update can switch a flag off again.
var certificateBooleanPayloadKeys = []string{
	"must_staple",
	"lego_disable_cname_support",
	"disable_authoritative_ns_propagation",
	"enable_common_name",
	"revoke_old",
}

// certificateReferencePayloadKeys are the controller configuration references
// that live in the payload because the shard has no column for them. They point
// at controller-owned DNS credentials and ACME accounts, so the values are kept
// as non-negative JSON integers and an update can move a reference or clear it
// again.
var certificateReferencePayloadKeys = []string{
	"dns_credential_id",
	"acme_user_id",
}

// updatedCertificatePayload applies the request payload over the stored payload
// as a full-field update. Unknown keys are copied through, a supplied key wins,
// the documented boolean flags are written explicitly (absent means false) and
// the controller configuration references are written explicitly (absent means
// zero), so a modify request can both set and clear them; unrelated keys such as
// the issuance log or the ACME resource identifiers stay on the record.
// payload.legacy_id always keeps the stored value.
func updatedCertificatePayload(current, incoming certshard.Payload) (certshard.Payload, error) {
	out := clonePayload(current)
	for key, raw := range incoming {
		if key == LegacyIDKey {
			// The node legacy id is not editable through certs.update.
			continue
		}
		out[key] = raw
	}
	for _, key := range certificateBooleanPayloadKeys {
		value := false
		if raw, ok := incoming[key]; ok {
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) {
				if err := json.Unmarshal(trimmed, &value); err != nil {
					return nil, fmt.Errorf("record.payload.%s must be a boolean: %w", key, err)
				}
			}
		}
		out[key] = json.RawMessage(strconv.FormatBool(value))
	}
	for _, key := range certificateReferencePayloadKeys {
		var value int64
		if raw, ok := incoming[key]; ok {
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) {
				if err := json.Unmarshal(trimmed, &value); err != nil {
					return nil, fmt.Errorf("record.payload.%s must be a non-negative integer: %w", key, err)
				}
			}
		}
		if value < 0 {
			return nil, fmt.Errorf("record.payload.%s must be a non-negative integer: %d", key, value)
		}
		out[key] = json.RawMessage(strconv.FormatInt(value, 10))
	}
	if raw, ok := current[LegacyIDKey]; ok {
		out[LegacyIDKey] = raw
	} else {
		delete(out, LegacyIDKey)
	}
	return out, nil
}
