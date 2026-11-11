package nodeapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// Certificate is one certificate record in the controller HTTP shape. The JSON
// field names follow model.Cert and the certificate UI; the adapter adds the
// node-owned identities (legacy_id, uid, node_key).
//
// The record carries no certificate material. The private key, leaf and issuer
// certificate stay sealed in the node database.
type Certificate struct {
	// ID is the transitional per-node integer id (payload.legacy_id). It is
	// zero for a node record that was never seeded from a controller row; such
	// a record is addressable by uid only.
	ID uint64 `json:"id"`
	// LegacyID is the same transitional integer id under its own name. The
	// HTTP path keeps using ID while a caller can distinguish a record that has
	// no legacy id (both zero) from the id being unavailable.
	LegacyID uint64 `json:"legacy_id"`
	// UID is the node-owned external identity. It is the only portable
	// cross-node identifier.
	UID string `json:"uid"`
	// NodeKey is the node database key the record was read from: "0" for the
	// local full core, the decimal node id for a runtime node.
	NodeKey string `json:"node_key"`

	Name                  string   `json:"name"`
	Domains               []string `json:"domains"`
	Filename              string   `json:"filename"`
	SSLCertificatePath    string   `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string   `json:"ssl_certificate_key_path"`
	Fingerprint           string   `json:"fingerprint"`
	AutoCert              int      `json:"auto_cert"`
	ChallengeMethod       string   `json:"challenge_method"`
	Profile               string   `json:"profile"`
	// DNSCredentialID and ACMEUserID are controller configuration-plane
	// references. The node seeder does not copy them into the record yet, so
	// they are zero unless the payload carries them explicitly.
	DNSCredentialID uint64   `json:"dns_credential_id"`
	ACMEUserID      uint64   `json:"acme_user_id"`
	KeyType         string   `json:"key_type"`
	SyncNodeIDs     []uint64 `json:"sync_node_ids"`
	IssueNodeID     uint64   `json:"issue_node_id"`

	MustStaple                        bool              `json:"must_staple"`
	LegoDisableCNAMESupport           bool              `json:"lego_disable_cname_support"`
	DisableAuthoritativeNSPropagation bool              `json:"disable_authoritative_ns_propagation"`
	EnableCommonName                  bool              `json:"enable_common_name"`
	RevokeOld                         bool              `json:"revoke_old"`
	SelfSignedConfig                  *SelfSignedConfig `json:"self_signed_config,omitempty"`

	Status        string     `json:"status"`
	LastError     string     `json:"last_error"`
	LastAttemptAt *time.Time `json:"last_attempt_at"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// SelfSignedConfig mirrors model.SelfSignedCertConfig so the DTO stays
// independent of the controller model.
type SelfSignedConfig struct {
	IPAddresses  []string `json:"ip_addresses"`
	ValidityDays int      `json:"validity_days"`
}

// ListResult is one page of certificate records in the controller list shape.
// Total and TotalPages are best-effort; see the package documentation.
type ListResult struct {
	Data       []Certificate `json:"data"`
	Total      int64         `json:"total"`
	Page       int           `json:"page"`
	PageSize   int           `json:"page_size"`
	TotalPages int64         `json:"total_pages"`
}

// nodeRecord is the certs.list and certs.get element: the node certificate
// record plus the transitional legacy id and the opaque payload. It mirrors
// certnode.CertView without importing the node implementation into the
// controller adapter.
type nodeRecord struct {
	UID                   string                     `json:"uid"`
	Name                  string                     `json:"name"`
	Filename              string                     `json:"filename"`
	SSLCertificatePath    string                     `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string                     `json:"ssl_certificate_key_path"`
	Fingerprint           string                     `json:"fingerprint"`
	Domains               []string                   `json:"domains"`
	AutoCert              int                        `json:"auto_cert"`
	ChallengeMethod       string                     `json:"challenge_method"`
	Profile               string                     `json:"profile"`
	KeyType               string                     `json:"key_type"`
	IssueNodeID           uint64                     `json:"issue_node_id"`
	SyncNodeIDs           []uint64                   `json:"sync_node_ids"`
	Status                string                     `json:"status"`
	LastError             string                     `json:"last_error"`
	LastAttemptAt         *time.Time                 `json:"last_attempt_at"`
	CreatedAt             time.Time                  `json:"created_at"`
	UpdatedAt             time.Time                  `json:"updated_at"`
	LegacyID              *int64                     `json:"legacy_id"`
	Payload               map[string]json.RawMessage `json:"payload"`
}

// mapRecord converts one node record to the controller HTTP shape. The legacy
// id comes from the top-level field the module renders, falling back to
// payload.legacy_id so a response that only carries the payload still maps.
func mapRecord(record nodeRecord, nodeKey string) (Certificate, error) {
	legacyID, err := recordLegacyID(record)
	if err != nil {
		return Certificate{}, err
	}
	certificate := Certificate{
		ID:                    legacyID,
		LegacyID:              legacyID,
		UID:                   record.UID,
		NodeKey:               nodeKey,
		Name:                  record.Name,
		Domains:               nonNilStrings(record.Domains),
		Filename:              record.Filename,
		SSLCertificatePath:    record.SSLCertificatePath,
		SSLCertificateKeyPath: record.SSLCertificateKeyPath,
		Fingerprint:           record.Fingerprint,
		AutoCert:              record.AutoCert,
		ChallengeMethod:       record.ChallengeMethod,
		Profile:               record.Profile,
		KeyType:               record.KeyType,
		SyncNodeIDs:           nonNilUint64s(record.SyncNodeIDs),
		IssueNodeID:           record.IssueNodeID,
		Status:                record.Status,
		LastError:             record.LastError,
		LastAttemptAt:         record.LastAttemptAt,
		CreatedAt:             record.CreatedAt,
		UpdatedAt:             record.UpdatedAt,
	}
	if certificate.MustStaple, err = payloadBool(record.Payload, "must_staple"); err != nil {
		return Certificate{}, err
	}
	if certificate.LegoDisableCNAMESupport, err = payloadBool(record.Payload, "lego_disable_cname_support"); err != nil {
		return Certificate{}, err
	}
	if certificate.DisableAuthoritativeNSPropagation, err = payloadBool(record.Payload, "disable_authoritative_ns_propagation"); err != nil {
		return Certificate{}, err
	}
	if certificate.EnableCommonName, err = payloadBool(record.Payload, "enable_common_name"); err != nil {
		return Certificate{}, err
	}
	if certificate.RevokeOld, err = payloadBool(record.Payload, "revoke_old"); err != nil {
		return Certificate{}, err
	}
	if certificate.SelfSignedConfig, err = payloadSelfSignedConfig(record.Payload); err != nil {
		return Certificate{}, err
	}
	if certificate.DNSCredentialID, err = payloadUint64(record.Payload, "dns_credential_id"); err != nil {
		return Certificate{}, err
	}
	if certificate.ACMEUserID, err = payloadUint64(record.Payload, "acme_user_id"); err != nil {
		return Certificate{}, err
	}
	return certificate, nil
}

// recordLegacyID returns the transitional integer identity of one record. The
// top-level value wins; the payload key is the fallback.
func recordLegacyID(record nodeRecord) (uint64, error) {
	if record.LegacyID != nil {
		if *record.LegacyID < 0 {
			return 0, fmt.Errorf("legacy_id must not be negative: %d", *record.LegacyID)
		}
		return uint64(*record.LegacyID), nil
	}
	return payloadLegacyID(record.Payload)
}

// payloadLegacyID decodes payload.legacy_id, which the node seeder writes as a
// canonical JSON integer.
func payloadLegacyID(payload map[string]json.RawMessage) (uint64, error) {
	raw, ok := payload["legacy_id"]
	if !ok {
		return 0, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, nil
	}
	var value int64
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return 0, fmt.Errorf("payload.legacy_id must be an integer: %w", err)
	}
	if value < 0 {
		return 0, fmt.Errorf("payload.legacy_id must not be negative: %d", value)
	}
	return uint64(value), nil
}

// payloadBool decodes an optional boolean payload key. A missing or null value
// is false.
func payloadBool(payload map[string]json.RawMessage, key string) (bool, error) {
	trimmed, ok := payloadValue(payload, key)
	if !ok {
		return false, nil
	}
	var value bool
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return false, fmt.Errorf("payload.%s must be a boolean: %w", key, err)
	}
	return value, nil
}

// payloadUint64 decodes an optional non-negative integer payload key.
func payloadUint64(payload map[string]json.RawMessage, key string) (uint64, error) {
	trimmed, ok := payloadValue(payload, key)
	if !ok {
		return 0, nil
	}
	var value int64
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return 0, fmt.Errorf("payload.%s must be an integer: %w", key, err)
	}
	if value < 0 {
		return 0, fmt.Errorf("payload.%s must not be negative: %d", key, value)
	}
	return uint64(value), nil
}

// payloadSelfSignedConfig decodes the optional self_signed_config payload key.
func payloadSelfSignedConfig(payload map[string]json.RawMessage) (*SelfSignedConfig, error) {
	trimmed, ok := payloadValue(payload, "self_signed_config")
	if !ok {
		return nil, nil
	}
	var config SelfSignedConfig
	if err := json.Unmarshal(trimmed, &config); err != nil {
		return nil, fmt.Errorf("payload.self_signed_config is invalid: %w", err)
	}
	if config.IPAddresses == nil {
		config.IPAddresses = []string{}
	}
	return &config, nil
}

// payloadValue returns the trimmed JSON value of a payload key and reports
// whether it is present and not null.
func payloadValue(payload map[string]json.RawMessage, key string) ([]byte, bool) {
	raw, ok := payload[key]
	if !ok {
		return nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

// nonNilStrings returns an empty slice instead of nil so the HTTP shape always
// renders a list.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// nonNilUint64s returns an empty slice instead of nil so the HTTP shape always
// renders a list.
func nonNilUint64s(values []uint64) []uint64 {
	if values == nil {
		return []uint64{}
	}
	return values
}
