package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

// Format is the archive format identifier carried in the metadata.
const Format = "node-db-export/v1"

// Table names of the archive groups and of the target node shards. They are the
// keys of the manifest table map.
const (
	// TableSites is the sites group.
	TableSites = "sites"
	// TableStreams is the streams group.
	TableStreams = "streams"
	// TableAccessLists is the access_lists group.
	TableAccessLists = "access_lists"
	// TableUpstreamConfigs is the upstream_configs group.
	TableUpstreamConfigs = "upstream_configs"
	// TableCertificates is the certificates group.
	TableCertificates = "certificates"
)

// TableOrder is the deterministic order in which the archive groups, the
// manifest entries and the verification output are rendered.
var TableOrder = []string{
	TableSites,
	TableStreams,
	TableAccessLists,
	TableUpstreamConfigs,
	TableCertificates,
}

// Secret policy values recorded in the metadata options.
const (
	// SecretPolicyMetadataOnly marks an archive that carries no certificate
	// material.
	SecretPolicyMetadataOnly = "metadata-only"
	// SecretPolicyMaterialIncluded marks an archive exported with
	// with_secrets; certificate material may be present.
	SecretPolicyMaterialIncluded = "material-included"
)

// ErrInvalidArchive reports an archive that violates the format or fails its
// integrity checks. Callers match it with errors.Is.
var ErrInvalidArchive = errors.New("legacy archive: invalid archive")

// Metadata describes where and how an archive was produced.
type Metadata struct {
	// Format is Format.
	Format string `json:"format"`
	// CreatedAt is the export time in UTC, truncated to seconds.
	CreatedAt time.Time `json:"created_at"`
	// Source identifies the controller database and the target node.
	Source Source `json:"source"`
	// Options records the export decisions, including the secret policy.
	Options Options `json:"options"`
}

// Source identifies where the exported rows came from.
type Source struct {
	// AppVersion is the controller application version that ran the export.
	AppVersion string `json:"app_version"`
	// Database is the controller database file the rows were read from.
	Database string `json:"database"`
	// NodeKey is the target node key. "0" is the local full core, which is
	// also the default of an unfiltered export.
	NodeKey string `json:"node_key"`
}

// Options records the export selection and the secret policy.
type Options struct {
	// WithSecrets reports whether certificate material was requested.
	WithSecrets bool `json:"with_secrets"`
	// IncludeLocal reports whether records without a sync-node policy were
	// included in a filtered export.
	IncludeLocal bool `json:"include_local"`
	// SecretPolicy is SecretPolicyMetadataOnly or SecretPolicyMaterialIncluded.
	SecretPolicy string `json:"secret_policy"`
}

// NamespaceMapping maps one controller namespace id to its stable external uid.
// The namespace record itself stays on the controller.
type NamespaceMapping struct {
	// LegacyID is the controller namespace id.
	LegacyID uint64 `json:"legacy_id"`
	// NamespaceUID is DeriveNamespaceUID(LegacyID).
	NamespaceUID string `json:"namespace_uid"`
}

// Manifest is the per-table summary used to verify an import.
type Manifest struct {
	// Tables maps a table name to its record count and aggregate hash.
	Tables map[string]TableManifest `json:"tables"`
}

// TableManifest is the summary of one archive table.
type TableManifest struct {
	// Count is the number of records in the table.
	Count int `json:"count"`
	// Hash is AggregateHash over the record projections keyed by uid.
	Hash string `json:"hash"`
}

// SiteRecord is one exported site. SHA256 is the canonical content hash.
type SiteRecord struct {
	UID           string    `json:"uid"`
	SHA256        string    `json:"sha256"`
	LegacyID      uint64    `json:"legacy_id"`
	Path          string    `json:"path"`
	NamespaceUID  string    `json:"namespace_uid,omitempty"`
	Description   string    `json:"description,omitempty"`
	Advanced      bool      `json:"advanced"`
	RemoteEnabled bool      `json:"remote_enabled"`
	ManagedBy     string    `json:"managed_by,omitempty"`
	SyncNodeIDs   []uint64  `json:"sync_node_ids"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// StreamRecord is one exported stream. SHA256 is the canonical content hash.
type StreamRecord struct {
	UID           string    `json:"uid"`
	SHA256        string    `json:"sha256"`
	LegacyID      uint64    `json:"legacy_id"`
	Path          string    `json:"path"`
	NamespaceUID  string    `json:"namespace_uid,omitempty"`
	Advanced      bool      `json:"advanced"`
	RemoteEnabled bool      `json:"remote_enabled"`
	SyncNodeIDs   []uint64  `json:"sync_node_ids"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// AccessRule is one exported access-list rule. A ref rule keeps both the
// external reference (RefUID) and the legacy controller id (RefLegacyID) so the
// mapping is traceable, as required by rule X8 of the ownership contract.
type AccessRule struct {
	Type        string `json:"type"`
	Value       string `json:"value,omitempty"`
	RefUID      string `json:"ref_uid,omitempty"`
	RefLegacyID uint64 `json:"ref_legacy_id,omitempty"`
	Note        string `json:"note,omitempty"`
}

// AccessListRecord is one exported access list. SHA256 is the canonical content
// hash.
type AccessListRecord struct {
	UID       string       `json:"uid"`
	SHA256    string       `json:"sha256"`
	LegacyID  uint64       `json:"legacy_id"`
	Name      string       `json:"name"`
	Slug      string       `json:"slug"`
	Fallback  string       `json:"fallback"`
	Rules     []AccessRule `json:"rules"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// UpstreamConfigRecord is one exported upstream config. SHA256 is the canonical
// content hash.
type UpstreamConfigRecord struct {
	UID       string    `json:"uid"`
	SHA256    string    `json:"sha256"`
	LegacyID  uint64    `json:"legacy_id"`
	Socket    string    `json:"socket"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SelfSignedConfig mirrors the controller self-signed generation parameters.
type SelfSignedConfig struct {
	IPAddresses  []string `json:"ip_addresses"`
	ValidityDays int      `json:"validity_days"`
}

// CertExtra holds the controller certificate fields that have no dedicated node
// shard column. The node shard stores them in its JSON payload. Certificate
// material is never part of Extra.
type CertExtra struct {
	MustStaple                        bool              `json:"must_staple"`
	LegoDisableCNAMESupport           bool              `json:"lego_disable_cname_support"`
	DisableAuthoritativeNSPropagation bool              `json:"disable_authoritative_ns_propagation"`
	EnableCommonName                  bool              `json:"enable_common_name"`
	RevokeOld                         bool              `json:"revoke_old"`
	SelfSignedConfig                  *SelfSignedConfig `json:"self_signed_config,omitempty"`
	Log                               string            `json:"log,omitempty"`
}

// Material is the secret certificate resource. It is only present in an archive
// whose metadata records SecretPolicyMaterialIncluded.
type Material struct {
	Domain            string `json:"domain,omitempty"`
	PrivateKey        []byte `json:"private_key,omitempty"`
	Certificate       []byte `json:"certificate,omitempty"`
	IssuerCertificate []byte `json:"issuer_certificate,omitempty"`
	CSR               []byte `json:"csr,omitempty"`
}

// Empty reports whether the material carries no bytes.
func (m Material) Empty() bool {
	return m.Domain == "" && len(m.PrivateKey) == 0 && len(m.Certificate) == 0 &&
		len(m.IssuerCertificate) == 0 && len(m.CSR) == 0
}

// CertificateRecord is one exported certificate. SHA256 is the canonical content
// hash over the whole record, including material when it is present.
type CertificateRecord struct {
	UID                   string     `json:"uid"`
	SHA256                string     `json:"sha256"`
	LegacyID              uint64     `json:"legacy_id"`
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
	Extra                 CertExtra  `json:"extra"`
	Material              *Material  `json:"material,omitempty"`
}

// Archive is one node-db-export/v1 document.
type Archive struct {
	Metadata        Metadata               `json:"metadata"`
	Manifest        Manifest               `json:"manifest"`
	NamespaceUIDs   []NamespaceMapping     `json:"namespace_uids"`
	Sites           []SiteRecord           `json:"sites"`
	Streams         []StreamRecord         `json:"streams"`
	AccessLists     []AccessListRecord     `json:"access_lists"`
	UpstreamConfigs []UpstreamConfigRecord `json:"upstream_configs"`
	Certificates    []CertificateRecord    `json:"certificates"`
}

// TableCounts returns the number of records per table.
func (a *Archive) TableCounts() map[string]int {
	return map[string]int{
		TableSites:           len(a.Sites),
		TableStreams:         len(a.Streams),
		TableAccessLists:     len(a.AccessLists),
		TableUpstreamConfigs: len(a.UpstreamConfigs),
		TableCertificates:    len(a.Certificates),
	}
}

// Hash returns the hex SHA-256 of the canonical JSON encoding of value. The
// encoding uses Go's deterministic JSON field order and sorted map keys.
func hashJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("legacy archive: encode canonical JSON: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// AggregateHash returns the deterministic SHA-256 over the sorted uid/hash pairs
// of one table. It uses the same algorithm as the nginx shard verification, so a
// manifest hash and a hash recomputed from a node database are comparable.
func AggregateHash(table string, records map[string]string) string {
	uids := make([]string, 0, len(records))
	for uid := range records {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	hash := sha256.New()
	writeField := func(value string) {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	writeField(table)
	for _, uid := range uids {
		writeField(uid)
		writeField(records[uid])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// canonicalTime normalizes a timestamp to UTC with second precision so the
// canonical JSON of a record is stable across databases and JSON round trips.
func canonicalTime(value time.Time) time.Time {
	if value.IsZero() {
		return value
	}
	return value.UTC().Truncate(time.Second)
}

// contentHash returns the canonical content hash of a record whose SHA256 field
// is cleared, so sealing an already sealed record is idempotent.
func (r SiteRecord) contentHash() (string, error) {
	copy := r
	copy.SHA256 = ""
	return hashJSON(copy)
}

// seal sets the canonical content hash of the record.
func (r *SiteRecord) seal() error {
	digest, err := r.contentHash()
	if err != nil {
		return err
	}
	r.SHA256 = digest
	return nil
}

// contentHash returns the canonical content hash of a record whose SHA256 field
// is cleared.
func (r StreamRecord) contentHash() (string, error) {
	copy := r
	copy.SHA256 = ""
	return hashJSON(copy)
}

// seal sets the canonical content hash of the record.
func (r *StreamRecord) seal() error {
	digest, err := r.contentHash()
	if err != nil {
		return err
	}
	r.SHA256 = digest
	return nil
}

// contentHash returns the canonical content hash of a record whose SHA256 field
// is cleared.
func (r AccessListRecord) contentHash() (string, error) {
	copy := r
	copy.SHA256 = ""
	return hashJSON(copy)
}

// seal sets the canonical content hash of the record.
func (r *AccessListRecord) seal() error {
	digest, err := r.contentHash()
	if err != nil {
		return err
	}
	r.SHA256 = digest
	return nil
}

// contentHash returns the canonical content hash of a record whose SHA256 field
// is cleared.
func (r UpstreamConfigRecord) contentHash() (string, error) {
	copy := r
	copy.SHA256 = ""
	return hashJSON(copy)
}

// seal sets the canonical content hash of the record.
func (r *UpstreamConfigRecord) seal() error {
	digest, err := r.contentHash()
	if err != nil {
		return err
	}
	r.SHA256 = digest
	return nil
}

// contentHash returns the canonical content hash of a record whose SHA256 field
// is cleared.
func (r CertificateRecord) contentHash() (string, error) {
	copy := r
	copy.SHA256 = ""
	return hashJSON(copy)
}

// seal sets the canonical content hash of the record.
func (r *CertificateRecord) seal() error {
	digest, err := r.contentHash()
	if err != nil {
		return err
	}
	r.SHA256 = digest
	return nil
}

// hasMaterial reports whether any certificate record carries material.
func (a *Archive) hasMaterial() bool {
	for index := range a.Certificates {
		if a.Certificates[index].Material != nil {
			return true
		}
	}
	return false
}
