package certnode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// LegacyIDKey is the certificate payload key that carries the transitional
// integer identity. The legacy id is the controller certificate row id; it
// exists only so the controller and the current HTTP surface can keep using
// integer path ids while node records are addressed by uid. uid remains the
// external, cross-node identity: a legacy id is scoped to one node and must
// never be used as a cross-node reference.
const LegacyIDKey = "legacy_id"

// CertView is a certificate record together with the transitional legacy id
// decoded from its payload. It is the certs.get and certs.list element, so both
// actions return the legacy_id alongside the node-owned uid.
type CertView struct {
	certshard.Cert
	// LegacyID is the controller certificate id carried in payload.legacy_id.
	// It is nil for a record that was seeded without one.
	LegacyID *int64 `json:"legacy_id,omitempty"`
}

// LegacyID returns the transitional integer identity stored in the record
// payload, or nil when the payload does not carry one.
func LegacyID(cert certshard.Cert) (*int64, error) {
	return legacyIDFromPayload(cert.Payload)
}

// legacyIDFromPayload decodes and validates payload.legacy_id. The value must
// be a JSON integer (fractional numbers and strings are rejected) and must not
// be negative.
func legacyIDFromPayload(payload certshard.Payload) (*int64, error) {
	raw, ok := payload[LegacyIDKey]
	if !ok {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var value int64
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return nil, fmt.Errorf("payload.%s must be an integer: %w", LegacyIDKey, err)
	}
	if value < 0 {
		return nil, fmt.Errorf("payload.%s must not be negative: %d", LegacyIDKey, value)
	}
	return &value, nil
}

// setLegacyID returns a copy of payload that carries the legacy id as a
// canonical JSON integer. The input map is never mutated.
func setLegacyID(payload certshard.Payload, id int64) (certshard.Payload, error) {
	if id < 0 {
		return nil, fmt.Errorf("legacy_id must not be negative: %d", id)
	}
	out := clonePayload(payload)
	out[LegacyIDKey] = json.RawMessage(strconv.FormatInt(id, 10))
	return out, nil
}

// mergeLegacyID folds the optional top-level legacy_id of a seed record into
// its payload. A value present in both places must agree. Without a top-level
// value the payload value is validated in place.
func mergeLegacyID(payload certshard.Payload, legacyID *int64) (certshard.Payload, error) {
	current, err := legacyIDFromPayload(payload)
	if err != nil {
		return nil, err
	}
	if legacyID == nil {
		return payload, nil
	}
	if *legacyID < 0 {
		return nil, fmt.Errorf("legacy_id must not be negative: %d", *legacyID)
	}
	if current != nil && *current != *legacyID {
		return nil, fmt.Errorf("legacy_id %d conflicts with payload.%s %d", *legacyID, LegacyIDKey, *current)
	}
	return setLegacyID(payload, *legacyID)
}

// clonePayload returns a copy of a payload map. It returns an empty map for a
// nil payload so the caller always receives a writable object.
func clonePayload(payload certshard.Payload) certshard.Payload {
	out := make(certshard.Payload, len(payload)+1)
	for key, value := range payload {
		out[key] = value
	}
	return out
}

// newCertView decodes the legacy id of a stored record.
func newCertView(cert certshard.Cert) (CertView, error) {
	legacy, err := LegacyID(cert)
	if err != nil {
		return CertView{}, fmt.Errorf("certificate %s: %w", cert.UID, err)
	}
	return CertView{Cert: cert, LegacyID: legacy}, nil
}
