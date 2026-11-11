package certnode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// SeedFile is one certificate file entry carried by the certs.seed action. Path
// is opaque: the shard stores it and never opens it.
type SeedFile struct {
	// Kind is one of the certshard file kinds.
	Kind string `json:"kind"`
	// Path is the certificate file path on the node.
	Path string `json:"path"`
	// SHA256 is the lower-case hex digest of the file content when known.
	SHA256 string `json:"sha256,omitempty"`
	// Size is the file size in bytes when known.
	Size int64 `json:"size,omitempty"`
	// UpdatedAt is the recorded modification time when known.
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// SeedMaterial is the optional certificate material carried by certs.seed. The
// JSON names follow the certificate resource; both issuer_certificate and the
// controller-style issuerCertificate are accepted for compatibility. Material
// is sealed before it reaches the database and is never logged.
type SeedMaterial struct {
	// Domain is the primary domain recorded in the resource.
	Domain string `json:"domain,omitempty"`
	// PrivateKey is the PEM encoded private key.
	PrivateKey []byte `json:"private_key,omitempty"`
	// Certificate is the PEM encoded leaf certificate.
	Certificate []byte `json:"certificate,omitempty"`
	// IssuerCertificate is the PEM encoded issuer or intermediate certificate.
	IssuerCertificate []byte `json:"issuer_certificate,omitempty"`
	// CSR is the PEM encoded certificate signing request.
	CSR []byte `json:"csr,omitempty"`
}

// UnmarshalJSON accepts both issuer_certificate and issuerCertificate so a
// controller resource can be forwarded without a field-name translation.
func (m *SeedMaterial) UnmarshalJSON(data []byte) error {
	var raw struct {
		Domain                 string `json:"domain"`
		PrivateKey             []byte `json:"private_key"`
		Certificate            []byte `json:"certificate"`
		IssuerCertificate      []byte `json:"issuer_certificate"`
		IssuerCertificateCamel []byte `json:"issuerCertificate"`
		CSR                    []byte `json:"csr"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	issuer := raw.IssuerCertificate
	if len(issuer) == 0 {
		issuer = raw.IssuerCertificateCamel
	}
	*m = SeedMaterial{
		Domain:            raw.Domain,
		PrivateKey:        raw.PrivateKey,
		Certificate:       raw.Certificate,
		IssuerCertificate: issuer,
		CSR:               raw.CSR,
	}
	return nil
}

// Empty reports whether every material field is empty.
func (m SeedMaterial) Empty() bool {
	return len(m.Domain) == 0 && len(m.PrivateKey) == 0 &&
		len(m.Certificate) == 0 && len(m.IssuerCertificate) == 0 && len(m.CSR) == 0
}

// SeedCertificate is one certificate record in a certs.seed payload. UID is the
// external identity; when it is empty the node resolves the record by filename
// and generates a new uid only when no record matches.
type SeedCertificate struct {
	// UID is the RFC 4122 external identity. An empty value is resolved by
	// filename.
	UID string `json:"uid,omitempty"`
	// LegacyID is the transitional controller certificate id. It is folded
	// into payload.legacy_id and lets the controller resolve node + legacy id
	// to the uid. It is not an external cross-node identity.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// Name is the human-readable certificate name.
	Name string `json:"name,omitempty"`
	// Filename is the nginx configuration filename that references the
	// certificate.
	Filename string `json:"filename,omitempty"`
	// SSLCertificatePath is the configured certificate file path.
	SSLCertificatePath string `json:"ssl_certificate_path,omitempty"`
	// SSLCertificateKeyPath is the configured private key file path.
	SSLCertificateKeyPath string `json:"ssl_certificate_key_path,omitempty"`
	// Fingerprint is the certificate fingerprint recorded by the controller.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Domains lists the certificate domains.
	Domains []string `json:"domains,omitempty"`
	// AutoCert is the controller auto-cert state.
	AutoCert int `json:"auto_cert,omitempty"`
	// ChallengeMethod is the ACME challenge method.
	ChallengeMethod string `json:"challenge_method,omitempty"`
	// Profile is the ACME profile.
	Profile string `json:"profile,omitempty"`
	// KeyType is the certificate key type.
	KeyType string `json:"key_type,omitempty"`
	// IssueNodeID records where the material was produced; zero is the local
	// full core.
	IssueNodeID uint64 `json:"issue_node_id,omitempty"`
	// SyncNodeIDs lists the deployment targets.
	SyncNodeIDs []uint64 `json:"sync_node_ids,omitempty"`
	// Status is the last issuance state.
	Status string `json:"status,omitempty"`
	// LastError is the last issuance error.
	LastError string `json:"last_error,omitempty"`
	// LastAttemptAt is the last issuance attempt time.
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	// Payload carries non-secret certificate fields without a shard column.
	Payload certshard.Payload `json:"payload,omitempty"`
	// Files is the complete certificate file set of the record. A nil slice is
	// treated as an empty set, because a seed is authoritative.
	Files []SeedFile `json:"files,omitempty"`
	// Material is the optional certificate material. It is sealed through the
	// node database sealer.
	Material *SeedMaterial `json:"material,omitempty"`
}

// SeedPayload is the certs.seed action payload.
type SeedPayload struct {
	// NodeKey is the target node key. It is informational inside the payload;
	// the action resolves the database node key from its parameters.
	NodeKey string `json:"node_key,omitempty"`
	// Certificates is the node slice to upsert.
	Certificates []SeedCertificate `json:"certificates"`
}

// SeedReport is the certs.seed response.
type SeedReport struct {
	OK      bool   `json:"ok"`
	Path    string `json:"path"`
	NodeKey string `json:"node_key"`
	Created int    `json:"created"`
	Updated int    `json:"updated"`
	Skipped int    `json:"skipped"`
}

// Seed upserts the payload records. A record is addressed by uid first and by
// filename when the uid is empty, so repeating a seed neither duplicates a
// record nor changes the version of an unchanged one. Material is sealed in the
// same transaction as the record. An optional top-level legacy_id is folded
// into payload.legacy_id; a payload that already carries the key is validated
// and kept as-is.
func (n *Node) Seed(ctx context.Context, payload SeedPayload) (SeedReport, error) {
	report := SeedReport{OK: true, Path: n.Path(), NodeKey: n.nodeKey}
	records := make([]certshard.ImportCert, 0, len(payload.Certificates))
	for index := range payload.Certificates {
		record, err := n.seedRecord(ctx, payload.Certificates[index])
		if err != nil {
			return SeedReport{}, fmt.Errorf("certificate %d: %w", index, err)
		}
		records = append(records, record)
	}
	imported, err := n.store.Import(ctx, records)
	if err != nil {
		return SeedReport{}, err
	}
	report.Created = imported.Created
	report.Updated = imported.Updated
	report.Skipped = imported.Skipped
	return report, nil
}

// seedRecord converts one payload record, resolving its external identity.
func (n *Node) seedRecord(ctx context.Context, item SeedCertificate) (certshard.ImportCert, error) {
	uid, err := n.resolveSeedUID(ctx, item)
	if err != nil {
		return certshard.ImportCert{}, err
	}
	payload, err := mergeLegacyID(item.Payload, item.LegacyID)
	if err != nil {
		return certshard.ImportCert{}, err
	}
	files := make([]certshard.CertFile, 0, len(item.Files))
	for _, file := range item.Files {
		files = append(files, certshard.CertFile{
			Kind:      file.Kind,
			Path:      file.Path,
			SHA256:    file.SHA256,
			Size:      file.Size,
			UpdatedAt: file.UpdatedAt,
		})
	}
	cert := certshard.Cert{
		UID:                   uid,
		Name:                  item.Name,
		Filename:              item.Filename,
		SSLCertificatePath:    item.SSLCertificatePath,
		SSLCertificateKeyPath: item.SSLCertificateKeyPath,
		Fingerprint:           item.Fingerprint,
		Domains:               item.Domains,
		AutoCert:              item.AutoCert,
		ChallengeMethod:       item.ChallengeMethod,
		Profile:               item.Profile,
		KeyType:               item.KeyType,
		IssueNodeID:           item.IssueNodeID,
		SyncNodeIDs:           item.SyncNodeIDs,
		Status:                item.Status,
		LastError:             item.LastError,
		LastAttemptAt:         item.LastAttemptAt,
		Payload:               payload,
		Files:                 files,
	}
	record := certshard.ImportCert{Cert: cert}
	if item.Material != nil && !item.Material.Empty() {
		record.Material = &certshard.Material{
			Domain:            item.Material.Domain,
			PrivateKey:        item.Material.PrivateKey,
			Certificate:       item.Material.Certificate,
			IssuerCertificate: item.Material.IssuerCertificate,
			CSR:               item.Material.CSR,
		}
	}
	return record, nil
}

// resolveSeedUID resolves the external identity of one seed record. The
// identity is tried by uid first and by filename second: a supplied uid that is
// not stored yet adopts the uid of an existing record with the same filename,
// which keeps a legacy-imported record and a later deterministic seed on one
// row. A record with neither identity is assigned a fresh version 4 uid.
func (n *Node) resolveSeedUID(ctx context.Context, item SeedCertificate) (string, error) {
	filename := strings.TrimSpace(item.Filename)
	uid := strings.TrimSpace(item.UID)
	if uid != "" {
		normalized, err := certshard.NormalizeUID(uid)
		if err != nil {
			return "", err
		}
		_, err = n.store.Get(ctx, normalized)
		switch {
		case err == nil:
			return normalized, nil
		case !errors.Is(err, certshard.ErrNotFound):
			return "", err
		}
		if filename != "" {
			if existing, err := n.uidByFilename(ctx, filename); err == nil {
				return existing, nil
			} else if !errors.Is(err, certshard.ErrNotFound) {
				return "", err
			}
		}
		return normalized, nil
	}
	if filename != "" {
		existing, err := n.uidByFilename(ctx, filename)
		switch {
		case err == nil:
			return existing, nil
		case !errors.Is(err, certshard.ErrNotFound):
			return "", err
		}
	}
	generated, err := certshard.NewUID()
	if err != nil {
		return "", err
	}
	return generated, nil
}

// uidByFilename returns the uid of the record with the given configuration
// filename. The shard does not enforce filename uniqueness, so the first record
// in uid order wins.
func (n *Node) uidByFilename(ctx context.Context, filename string) (string, error) {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return "", fmt.Errorf("%w: empty filename", certshard.ErrNotFound)
	}
	certs, err := n.store.List(ctx, certshard.ListOptions{
		Filters: certshard.Filters{Filename: filename},
		Limit:   1,
	})
	if err != nil {
		return "", err
	}
	if len(certs) == 0 {
		return "", fmt.Errorf("%w: filename %q", certshard.ErrNotFound, filename)
	}
	return certs[0].UID, nil
}
