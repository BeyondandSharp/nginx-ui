package certshard

import (
	"encoding/json"
	"time"
)

// Certificate file kinds stored in cert_files.kind.
const (
	// FileKindCertificate marks the leaf certificate file.
	FileKindCertificate = "certificate"
	// FileKindPrivateKey marks the private key file.
	FileKindPrivateKey = "private_key"
	// FileKindIssuer marks an issuer or intermediate certificate file.
	FileKindIssuer = "issuer"
	// FileKindCSR marks a certificate signing request file.
	FileKindCSR = "csr"
	// FileKindOther marks any other certificate related file.
	FileKindOther = "other"
)

// Ordering values accepted by ListOptions.OrderBy.
const (
	// OrderByUID orders records by their external uid.
	OrderByUID = "uid"
	// OrderByName orders records by name and then uid.
	OrderByName = "name"
)

// Payload holds certificate fields that have no dedicated column. The values
// are opaque JSON. A payload must never carry certificate material: a write
// that names a material field is rejected with ErrMaterialInPayload.
type Payload map[string]json.RawMessage

// Cert is one certificate record owned by a node. It carries no certificate
// material; material lives in the sealed column and is read only through
// Store.GetMaterial.
type Cert struct {
	UID                   string     `json:"uid"`
	Name                  string     `json:"name"`
	Filename              string     `json:"filename"`
	SSLCertificatePath    string     `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string     `json:"ssl_certificate_key_path"`
	Fingerprint           string     `json:"fingerprint"`
	Domains               []string   `json:"domains"`
	AutoCert              int        `json:"auto_cert"`
	ChallengeMethod       string     `json:"challenge_method"`
	Profile               string     `json:"profile"`
	KeyType               string     `json:"key_type"`
	IssueNodeID           uint64     `json:"issue_node_id"`
	SyncNodeIDs           []uint64   `json:"sync_node_ids"`
	Status                string     `json:"status"`
	LastError             string     `json:"last_error"`
	LastAttemptAt         *time.Time `json:"last_attempt_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	Version               uint64     `json:"version"`
	Payload               Payload    `json:"payload,omitempty"`
	// Files is the certificate file metadata tracked for this record. A nil
	// slice means the write leaves the stored file set untouched; a non-nil
	// slice, including an empty one, replaces it.
	Files []CertFile `json:"files,omitempty"`
}

// CertFile is one certificate file tracked by the shard. Path is an opaque
// string: the shard stores it and never opens or resolves it.
type CertFile struct {
	CertUID   string     `json:"cert_uid"`
	Kind      string     `json:"kind"`
	Path      string     `json:"path"`
	SHA256    string     `json:"sha256,omitempty"`
	Size      int64      `json:"size,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Material is the secret certificate resource. The JSON field names match the
// controller CertificateResource so a record can round-trip through the storage
// contract unchanged. Material is never written to the database in plaintext;
// Store.SetMaterial seals it with the node database Sealer.
type Material struct {
	Domain            string `json:"domain,omitempty"`
	PrivateKey        []byte `json:"private_key"`
	Certificate       []byte `json:"certificate"`
	IssuerCertificate []byte `json:"issuerCertificate"`
	CSR               []byte `json:"csr"`
}

// Empty reports whether every material field is empty.
func (m Material) Empty() bool {
	return len(m.Domain) == 0 && len(m.PrivateKey) == 0 &&
		len(m.Certificate) == 0 && len(m.IssuerCertificate) == 0 && len(m.CSR) == 0
}

// Filters selects certificate records. A zero field does not filter; the
// pointer fields distinguish "no filter" from the legitimate value zero.
type Filters struct {
	NameLike    string  `json:"name_like,omitempty"`
	Filename    string  `json:"filename,omitempty"`
	Status      string  `json:"status,omitempty"`
	AutoCert    *int    `json:"auto_cert,omitempty"`
	IssueNodeID *uint64 `json:"issue_node_id,omitempty"`
}

// ListOptions selects a page of certificate records.
type ListOptions struct {
	Filters Filters
	// OrderBy is OrderByUID (the default) or OrderByName. Any other value
	// falls back to OrderByUID.
	OrderBy string
	// Desc reverses the stable order.
	Desc bool
	// Limit is the page size. Values below one use the storage contract
	// default and values above the maximum are clamped.
	Limit int
	// Offset is the number of records to skip.
	Offset int
}

// ImportCert is one record handed to Store.Import. The record's Files field is
// authoritative when it is non-nil. A nil Material leaves any stored sealed
// material untouched.
type ImportCert struct {
	Cert     Cert
	Material *Material
}

// ImportReport summarizes one Store.Import call.
type ImportReport struct {
	// Created counts records inserted by the call.
	Created int `json:"created"`
	// Updated counts existing records whose fields, files or material changed.
	Updated int `json:"updated"`
	// Skipped counts records that already matched the stored value.
	Skipped int `json:"skipped"`
}

// validFileKind reports whether kind is one of the documented file kinds.
func validFileKind(kind string) bool {
	switch kind {
	case FileKindCertificate, FileKindPrivateKey, FileKindIssuer, FileKindCSR, FileKindOther:
		return true
	default:
		return false
	}
}
