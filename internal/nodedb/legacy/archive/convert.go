package archive

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/nginxshard"
)

// NginxSite converts the archive record into its node shard form. The identity,
// namespace_uid, sync policy and timestamps are preserved; the legacy controller
// id stays in the archive record for traceability only.
func (r SiteRecord) NginxSite() nginxshard.Site {
	return nginxshard.Site{
		UID:           r.UID,
		Path:          r.Path,
		NamespaceUID:  r.NamespaceUID,
		Description:   r.Description,
		Advanced:      r.Advanced,
		RemoteEnabled: r.RemoteEnabled,
		ManagedBy:     r.ManagedBy,
		SyncNodeIDs:   r.SyncNodeIDs,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

// ShardHash returns the canonical content hash the node shard uses for a site.
func (r SiteRecord) ShardHash() (string, error) {
	return r.NginxSite().Hash()
}

// NginxStream converts the archive record into its node shard form.
func (r StreamRecord) NginxStream() nginxshard.Stream {
	return nginxshard.Stream{
		UID:           r.UID,
		Path:          r.Path,
		NamespaceUID:  r.NamespaceUID,
		Advanced:      r.Advanced,
		RemoteEnabled: r.RemoteEnabled,
		SyncNodeIDs:   r.SyncNodeIDs,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

// ShardHash returns the canonical content hash the node shard uses for a stream.
func (r StreamRecord) ShardHash() (string, error) {
	return r.NginxStream().Hash()
}

// NginxAccessList converts the archive record into its node shard form. The
// conversion mirrors the shard normalization (trimmed type and name, default
// fallback, no value on a ref rule) so the projection hash and the stored hash
// are identical.
func (r AccessListRecord) NginxAccessList() nginxshard.AccessList {
	rules := make([]nginxshard.AccessRule, len(r.Rules))
	for index, rule := range r.Rules {
		converted := nginxshard.AccessRule{
			Type:   strings.TrimSpace(rule.Type),
			Value:  rule.Value,
			RefUID: rule.RefUID,
			Note:   rule.Note,
		}
		switch converted.Type {
		case nginxshard.AccessRuleAllow, nginxshard.AccessRuleDeny:
			converted.RefUID = ""
		case nginxshard.AccessRuleRef:
			converted.Value = ""
		}
		rules[index] = converted
	}
	fallback := strings.TrimSpace(r.Fallback)
	if fallback == "" {
		fallback = nginxshard.FallbackDeny
	}
	return nginxshard.AccessList{
		UID:       r.UID,
		Name:      strings.TrimSpace(r.Name),
		Slug:      strings.TrimSpace(r.Slug),
		Fallback:  fallback,
		Rules:     rules,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
	}
}

// ShardHash returns the canonical content hash the node shard uses for an access
// list.
func (r AccessListRecord) ShardHash() (string, error) {
	return r.NginxAccessList().Hash()
}

// NginxUpstreamConfig converts the archive record into its node shard form.
func (r UpstreamConfigRecord) NginxUpstreamConfig() nginxshard.UpstreamConfig {
	return nginxshard.UpstreamConfig{
		UID:       r.UID,
		Socket:    r.Socket,
		Enabled:   r.Enabled,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
	}
}

// ShardHash returns the canonical content hash the node shard uses for an
// upstream config.
func (r UpstreamConfigRecord) ShardHash() (string, error) {
	return r.NginxUpstreamConfig().Hash()
}

// CertshardMaterial converts the archive material into the node shard material.
// It returns nil when the record carries no material.
func (r CertificateRecord) CertshardMaterial() *certshard.Material {
	if r.Material == nil {
		return nil
	}
	return &certshard.Material{
		Domain:            r.Material.Domain,
		PrivateKey:        append([]byte(nil), r.Material.PrivateKey...),
		Certificate:       append([]byte(nil), r.Material.Certificate...),
		IssuerCertificate: append([]byte(nil), r.Material.IssuerCertificate...),
		CSR:               append([]byte(nil), r.Material.CSR...),
	}
}

// CertFiles returns the file identities derived from the recorded certificate
// paths. The fingerprints are filled from the node filesystem by the import.
func (r CertificateRecord) CertFiles() []certshard.CertFile {
	files := make([]certshard.CertFile, 0, 2)
	if strings.TrimSpace(r.SSLCertificatePath) != "" {
		files = append(files, certshard.CertFile{Kind: certshard.FileKindCertificate, Path: r.SSLCertificatePath})
	}
	if strings.TrimSpace(r.SSLCertificateKeyPath) != "" {
		files = append(files, certshard.CertFile{Kind: certshard.FileKindPrivateKey, Path: r.SSLCertificateKeyPath})
	}
	return files
}

// CertshardPayload converts the non-secret controller fields without a shard
// column into the shard payload. It returns nil when every extra field is empty.
func (r CertificateRecord) CertshardPayload() certshard.Payload {
	extra := r.Extra
	if !extra.MustStaple && !extra.LegoDisableCNAMESupport &&
		!extra.DisableAuthoritativeNSPropagation && !extra.EnableCommonName &&
		!extra.RevokeOld && extra.SelfSignedConfig == nil && extra.Log == "" {
		return nil
	}
	payload := certshard.Payload{}
	add := func(key string, value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		payload[key] = encoded
		return nil
	}
	if err := add("must_staple", extra.MustStaple); err != nil {
		return nil
	}
	if err := add("lego_disable_cname_support", extra.LegoDisableCNAMESupport); err != nil {
		return nil
	}
	if err := add("disable_authoritative_ns_propagation", extra.DisableAuthoritativeNSPropagation); err != nil {
		return nil
	}
	if err := add("enable_common_name", extra.EnableCommonName); err != nil {
		return nil
	}
	if err := add("revoke_old", extra.RevokeOld); err != nil {
		return nil
	}
	if extra.SelfSignedConfig != nil {
		if err := add("self_signed_config", extra.SelfSignedConfig); err != nil {
			return nil
		}
	}
	if extra.Log != "" {
		if err := add("log", extra.Log); err != nil {
			return nil
		}
	}
	return payload
}

// CertshardCert converts the archive record into its node shard form. files are
// the file entries the caller computed from the node filesystem; nil leaves the
// stored file set untouched, so the import always passes the converted set.
func (r CertificateRecord) CertshardCert(files []certshard.CertFile) certshard.Cert {
	return certshard.Cert{
		UID:                   r.UID,
		Name:                  r.Name,
		Filename:              r.Filename,
		SSLCertificatePath:    r.SSLCertificatePath,
		SSLCertificateKeyPath: r.SSLCertificateKeyPath,
		Fingerprint:           r.Fingerprint,
		Domains:               r.Domains,
		AutoCert:              r.AutoCert,
		ChallengeMethod:       r.ChallengeMethod,
		Profile:               r.Profile,
		KeyType:               r.KeyType,
		IssueNodeID:           r.IssueNodeID,
		SyncNodeIDs:           r.SyncNodeIDs,
		Status:                r.Status,
		LastError:             r.LastError,
		LastAttemptAt:         r.LastAttemptAt,
		CreatedAt:             r.CreatedAt,
		UpdatedAt:             r.UpdatedAt,
		Payload:               r.CertshardPayload(),
		Files:                 files,
	}
}

// certMetadata is the canonical, node-owned projection of a certificate record.
// Version, timestamps and file fingerprints are excluded so equal logical
// records hash equally on the controller and on the node.
type certMetadata struct {
	UID                   string            `json:"uid"`
	Name                  string            `json:"name"`
	Filename              string            `json:"filename"`
	SSLCertificatePath    string            `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string            `json:"ssl_certificate_key_path"`
	Fingerprint           string            `json:"fingerprint"`
	Domains               []string          `json:"domains"`
	AutoCert              int               `json:"auto_cert"`
	ChallengeMethod       string            `json:"challenge_method"`
	Profile               string            `json:"profile"`
	KeyType               string            `json:"key_type"`
	IssueNodeID           uint64            `json:"issue_node_id"`
	SyncNodeIDs           []uint64          `json:"sync_node_ids"`
	Status                string            `json:"status"`
	LastError             string            `json:"last_error"`
	LastAttemptAt         string            `json:"last_attempt_at"`
	Payload               certshard.Payload `json:"payload"`
}

// canonicalOptionalTime renders an optional timestamp the same way the node
// shard stores it.
func canonicalOptionalTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// MetadataHash returns the canonical content hash of the certificate metadata,
// excluding material, file fingerprints and node-local timestamps.
func (r CertificateRecord) MetadataHash() (string, error) {
	return hashJSON(certMetadata{
		UID:                   r.UID,
		Name:                  r.Name,
		Filename:              r.Filename,
		SSLCertificatePath:    r.SSLCertificatePath,
		SSLCertificateKeyPath: r.SSLCertificateKeyPath,
		Fingerprint:           r.Fingerprint,
		Domains:               nonNilStrings(r.Domains),
		AutoCert:              r.AutoCert,
		ChallengeMethod:       r.ChallengeMethod,
		Profile:               r.Profile,
		KeyType:               r.KeyType,
		IssueNodeID:           r.IssueNodeID,
		SyncNodeIDs:           nonNilUint64s(r.SyncNodeIDs),
		Status:                r.Status,
		LastError:             r.LastError,
		LastAttemptAt:         canonicalOptionalTime(r.LastAttemptAt),
		Payload:               r.CertshardPayload(),
	})
}

// ShardHash returns the canonical content hash of the certificate metadata.
func (r CertificateRecord) ShardHash() (string, error) {
	return r.MetadataHash()
}

// CertMetadataHash returns the canonical content hash of a stored certificate
// record. It excludes the node-local version and timestamps, the material and
// the certificate file fingerprints.
func CertMetadataHash(cert certshard.Cert) (string, error) {
	return hashJSON(certMetadata{
		UID:                   cert.UID,
		Name:                  cert.Name,
		Filename:              cert.Filename,
		SSLCertificatePath:    cert.SSLCertificatePath,
		SSLCertificateKeyPath: cert.SSLCertificateKeyPath,
		Fingerprint:           cert.Fingerprint,
		Domains:               nonNilStrings(cert.Domains),
		AutoCert:              cert.AutoCert,
		ChallengeMethod:       cert.ChallengeMethod,
		Profile:               cert.Profile,
		KeyType:               cert.KeyType,
		IssueNodeID:           cert.IssueNodeID,
		SyncNodeIDs:           nonNilUint64s(cert.SyncNodeIDs),
		Status:                cert.Status,
		LastError:             cert.LastError,
		LastAttemptAt:         canonicalOptionalTime(cert.LastAttemptAt),
		Payload:               cert.Payload,
	})
}

// nonNilStrings returns an empty slice instead of nil so a canonical hash never
// depends on nil versus empty.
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

// addHash records one uid projection hash and rejects a duplicate uid.
func addHash(out map[string]string, table, uid, digest string) error {
	if _, exists := out[uid]; exists {
		return fmt.Errorf("%w: duplicate uid %q in table %s", ErrInvalidArchive, uid, table)
	}
	out[uid] = digest
	return nil
}

// tableHashes returns the node-owned projection hash of every record of one
// table, keyed by uid.
func (a *Archive) tableHashes(table string) (map[string]string, error) {
	switch table {
	case TableSites:
		out := make(map[string]string, len(a.Sites))
		for index := range a.Sites {
			digest, err := a.Sites[index].ShardHash()
			if err != nil {
				return nil, err
			}
			if err := addHash(out, table, a.Sites[index].UID, digest); err != nil {
				return nil, err
			}
		}
		return out, nil
	case TableStreams:
		out := make(map[string]string, len(a.Streams))
		for index := range a.Streams {
			digest, err := a.Streams[index].ShardHash()
			if err != nil {
				return nil, err
			}
			if err := addHash(out, table, a.Streams[index].UID, digest); err != nil {
				return nil, err
			}
		}
		return out, nil
	case TableAccessLists:
		out := make(map[string]string, len(a.AccessLists))
		for index := range a.AccessLists {
			digest, err := a.AccessLists[index].ShardHash()
			if err != nil {
				return nil, err
			}
			if err := addHash(out, table, a.AccessLists[index].UID, digest); err != nil {
				return nil, err
			}
		}
		return out, nil
	case TableUpstreamConfigs:
		out := make(map[string]string, len(a.UpstreamConfigs))
		for index := range a.UpstreamConfigs {
			digest, err := a.UpstreamConfigs[index].ShardHash()
			if err != nil {
				return nil, err
			}
			if err := addHash(out, table, a.UpstreamConfigs[index].UID, digest); err != nil {
				return nil, err
			}
		}
		return out, nil
	case TableCertificates:
		out := make(map[string]string, len(a.Certificates))
		for index := range a.Certificates {
			digest, err := a.Certificates[index].ShardHash()
			if err != nil {
				return nil, err
			}
			if err := addHash(out, table, a.Certificates[index].UID, digest); err != nil {
				return nil, err
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%w: unknown table %q", ErrInvalidArchive, table)
	}
}
