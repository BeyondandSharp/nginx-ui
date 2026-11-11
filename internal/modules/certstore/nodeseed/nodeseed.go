package nodeseed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/0xJacky/Nginx-UI/model"
)

// Options controls what one seed contains.
type Options struct {
	// WithMaterial forwards the certificate resource as well as the metadata.
	// The controller row is decrypted by the model serializer; the node seals it
	// again with its own database key. It is off by default because private keys
	// must not leave the controlling process without an explicit decision.
	//
	// Material is only forwarded to the local full core (node key 0). A runtime
	// node receives metadata only: its certificate material stays where it was
	// produced, and nothing is ever sent to a node that does not own the record.
	WithMaterial bool
	// AllowNonLocalMaterial lifts the local-only rule for an explicit caller,
	// such as a test or an audited one-time material migration. Production code
	// must not set it: material may only reach the node that owns the record.
	AllowNonLocalMaterial bool
}

// Seed is the controller snapshot for one node.
type Seed struct {
	// Certificates is the node slice. The slice is non-nil after Build.
	Certificates []certnode.SeedCertificate
}

// Counts returns the number of certificates in the seed.
func (s *Seed) Counts() map[string]int {
	if s == nil {
		return map[string]int{"certificates": 0}
	}
	return map[string]int{"certificates": len(s.Certificates)}
}

// HasMaterial reports whether any record of the seed carries certificate
// material. A seed with material may only be sent to the local node.
func (s *Seed) HasMaterial() bool {
	if s == nil {
		return false
	}
	for index := range s.Certificates {
		if s.Certificates[index].Material != nil {
			return true
		}
	}
	return false
}

// Params renders the certs.seed action parameters for one node key. The
// certificates array is always present so the payload shape never depends on
// whether a node has records.
func (s *Seed) Params(nodeKey string) map[string]any {
	certificates := []certnode.SeedCertificate{}
	if s != nil && s.Certificates != nil {
		certificates = s.Certificates
	}
	return map[string]any{
		"node_key":     nodeKey,
		"certificates": certificates,
	}
}

// metadataColumns selects the non-secret certificate columns. Selecting the
// resource column would make the model serializer decrypt a private key the
// node must never receive, so a metadata-only build omits it entirely.
var metadataColumns = []string{
	"id", "name", "domains", "filename",
	"ssl_certificate_path", "ssl_certificate_key_path", "fingerprint",
	"auto_cert", "challenge_method", "profile", "key_type", "sync_node_ids",
	"issue_node_id", "status", "last_error", "last_attempt_at",
	"must_staple", "lego_disable_cname_support",
	"disable_authoritative_ns_propagation", "enable_common_name",
	"revoke_old", "self_signed_config", "log",
}

// Build loads the controller certificate rows owned by nodeID. It only reads
// the controller database.
//
// Ownership follows the material: a record belongs to its issue_node_id, and a
// record without an issue node belongs to the local full core (node id 0).
// sync_node_ids are deployment targets, not owners, so a record is never
// seeded to a node that merely receives a copy of its files.
//
// The external uid is the deterministic version 5 identity the migration tool
// uses (archive.DeriveUID with the "cert" kind), so repeated seeds and legacy
// imports address the same record.
func Build(ctx context.Context, nodeID uint64, options Options) (*Seed, error) {
	return build(ctx, nodeID, options)
}

// BuildLocal loads the controller certificate rows owned by the local full
// core. The local node is the controller itself, so its material may travel
// with the seed when the caller asks for it.
func BuildLocal(ctx context.Context, options Options) (*Seed, error) {
	return Build(ctx, 0, options)
}

func build(ctx context.Context, nodeID uint64, options Options) (*Seed, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("controller database is unavailable")
	}
	query := db.WithContext(ctx).Model(&model.Cert{}).
		Where("COALESCE(issue_node_id, 0) = ?", nodeID).
		Order("id")
	if !options.WithMaterial {
		query = query.Select(metadataColumns)
	}
	var certs []model.Cert
	if err := query.Find(&certs).Error; err != nil {
		return nil, fmt.Errorf("list certificate records: %w", err)
	}
	seed := &Seed{Certificates: make([]certnode.SeedCertificate, 0, len(certs))}
	for index := range certs {
		seed.Certificates = append(seed.Certificates, SeedCertificate(&certs[index], options))
	}
	return seed, nil
}

// BuildRecord loads one controller certificate row and builds the seed for
// exactly that record. The renewal dispatcher uses it when the node does not
// have the record yet.
//
// The row is read in full so the payload can carry the ACME resource
// identifiers renewal needs (cert URL, stable URL, domain). The decrypted
// private key stays in memory: SeedCertificate forwards it only under the
// material policy of Options.
func BuildRecord(ctx context.Context, certID uint64, options Options) (*Seed, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("controller database is unavailable")
	}
	var cert model.Cert
	if err := db.WithContext(ctx).First(&cert, certID).Error; err != nil {
		return nil, fmt.Errorf("load certificate record %d: %w", certID, err)
	}
	return &Seed{Certificates: []certnode.SeedCertificate{SeedCertificate(&cert, options)}}, nil
}

// OwningNodeID returns the node that owns the certificate material: the issue
// node when one is recorded, otherwise the local full core (node id 0).
func OwningNodeID(cert *model.Cert) uint64 {
	if cert == nil || cert.IssueNodeID == 0 {
		return 0
	}
	return cert.IssueNodeID
}

// CertificateUID returns the deterministic external identity of a controller
// certificate record.
func CertificateUID(certID uint64) string {
	return archive.DeriveUID(archive.UIDKindCertificate, certID)
}

// SeedCertificate converts one controller certificate row into its node seed
// record. Material is forwarded only when the caller asked for it and the
// record belongs to the local node, or an explicit caller lifted that rule.
func SeedCertificate(cert *model.Cert, options Options) certnode.SeedCertificate {
	record := certnode.SeedCertificate{
		UID:                   CertificateUID(cert.ID),
		Name:                  cert.Name,
		Filename:              cert.Filename,
		SSLCertificatePath:    cert.SSLCertificatePath,
		SSLCertificateKeyPath: cert.SSLCertificateKeyPath,
		Fingerprint:           cert.Fingerprint,
		Domains:               nonNilStrings(cert.Domains),
		AutoCert:              cert.AutoCert,
		ChallengeMethod:       cert.ChallengeMethod,
		Profile:               cert.Profile,
		KeyType:               string(cert.KeyType),
		IssueNodeID:           cert.IssueNodeID,
		SyncNodeIDs:           nonNilUint64s(cert.SyncNodeIds),
		Status:                cert.Status,
		LastError:             cert.LastError,
		LastAttemptAt:         cert.LastAttemptAt,
		Payload:               certPayload(cert),
		Files:                 certFiles(cert),
	}
	if materialAllowed(cert, options) {
		record.Material = certMaterial(cert)
	}
	return record
}

// materialAllowed applies the material policy: material needs an explicit
// request and may only travel to the local node unless the caller lifted that
// rule for an audited migration.
func materialAllowed(cert *model.Cert, options Options) bool {
	if cert == nil || !options.WithMaterial {
		return false
	}
	if OwningNodeID(cert) == 0 {
		return true
	}
	return options.AllowNonLocalMaterial
}

// certPayload maps the controller fields without a shard column to the shard
// payload. The keys are the same ones the legacy archive uses. The transitional
// legacy_id is always present: it is the controller integer id that the
// certificate API still addresses (decision D2B), while the shard uid stays the
// portable identity.
func certPayload(cert *model.Cert) certshard.Payload {
	payload := certshard.Payload{}
	add := func(key string, value any) {
		encoded, err := json.Marshal(value)
		if err != nil {
			return
		}
		payload[key] = encoded
	}
	add("legacy_id", cert.ID)
	if cert.MustStaple {
		add("must_staple", true)
	}
	if cert.LegoDisableCNAMESupport {
		add("lego_disable_cname_support", true)
	}
	if cert.DisableAuthoritativeNSPropagation {
		add("disable_authoritative_ns_propagation", true)
	}
	if cert.EnableCommonName {
		add("enable_common_name", true)
	}
	if cert.RevokeOld {
		add("revoke_old", true)
	}
	if cert.SelfSignedConfig != nil {
		add("self_signed_config", cert.SelfSignedConfig)
	}
	if strings.TrimSpace(cert.Log) != "" {
		add("log", cert.Log)
	}
	if cert.Resource != nil {
		add("domain", cert.Resource.Domain)
		if resource := cert.Resource.Resource; resource != nil {
			if resource.ID != "" {
				add("acme_resource_id", resource.ID)
			}
			if resource.CertURL != "" {
				add("cert_url", resource.CertURL)
			}
			if resource.CertStableURL != "" {
				add("cert_stable_url", resource.CertStableURL)
			}
			if resource.PreferredChain != "" {
				add("preferred_chain", resource.PreferredChain)
			}
		}
	}
	return payload
}

// certFiles records the certificate and private-key paths of one record. The
// file digest and size are filled when the file is readable from the controller
// process, which is the case for the local full core; a remote node path is
// recorded without a digest and keeps the fingerprint it already has.
func certFiles(cert *model.Cert) []certnode.SeedFile {
	files := make([]certnode.SeedFile, 0, 2)
	add := func(kind, path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		sha, size := fileFingerprint(path)
		files = append(files, certnode.SeedFile{Kind: kind, Path: path, SHA256: sha, Size: size})
	}
	add(certshard.FileKindCertificate, cert.SSLCertificatePath)
	add(certshard.FileKindPrivateKey, cert.SSLCertificateKeyPath)
	return files
}

// fileFingerprint returns the hex SHA-256 and size of a readable file. A
// missing or unreadable file yields an empty digest and a zero size.
func fileFingerprint(path string) (string, int64) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0
	}
	return hex.EncodeToString(hash.Sum(nil)), size
}

// certMaterial converts the decrypted controller resource into the seed
// material. It returns nil when the resource is absent or empty.
func certMaterial(cert *model.Cert) *certnode.SeedMaterial {
	if cert.Resource == nil {
		return nil
	}
	resource := cert.Resource
	material := &certnode.SeedMaterial{
		Domain:            resource.Domain,
		PrivateKey:        resource.PrivateKey,
		Certificate:       resource.Certificate,
		IssuerCertificate: resource.IssuerCertificate,
		CSR:               resource.CSR,
	}
	if material.Empty() {
		return nil
	}
	return material
}

// NodeKey returns the decimal controller node id used as the node database
// directory name.
func NodeKey(nodeID uint64) string {
	return strconv.FormatUint(nodeID, 10)
}

// LocalNodeKey is the node key of the local full core.
const LocalNodeKey = "0"

// nonNilStrings returns an empty slice instead of nil.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// nonNilUint64s returns an empty slice instead of nil.
func nonNilUint64s(values []uint64) []uint64 {
	if values == nil {
		return []uint64{}
	}
	return values
}
