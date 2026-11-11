package certnode

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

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

// legacyIDCounterKey is the nodedb_meta key that stores the next legacy id of a
// node. The cert-store shard has no legacy id column, so the counter lives in
// the node base metadata next to node_key and format_version.
const legacyIDCounterKey = "cert_legacy_id_next"

// allocateLegacyID reserves the next node-local legacy id for certs.create. The
// counter is read, advanced and written inside one immediate transaction, so
// concurrent creates receive distinct ids. An id is never returned to the pool:
// a create that fails after the allocation consumes it, which keeps the
// sequence monotonic and unique.
func (n *Node) allocateLegacyID(ctx context.Context) (int64, error) {
	var allocated int64
	err := n.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		next, err := nextLegacyID(ctx, tx)
		if err != nil {
			return err
		}
		allocated = next
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO nodedb_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
			legacyIDCounterKey, strconv.FormatInt(next+1, 10)); err != nil {
			return fmt.Errorf("store the next legacy id: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("allocate legacy id: %w", err)
	}
	return allocated, nil
}

// nextLegacyID returns the id the next create may use without advancing the
// counter; allocateLegacyID stores the advanced value in the same transaction.
// A missing counter is initialised from the highest payload.legacy_id already
// stored on the node, so the first create after a seed continues the controller
// sequence instead of restarting at one.
func nextLegacyID(ctx context.Context, tx *sql.Tx) (int64, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT value FROM nodedb_meta WHERE key = ?", legacyIDCounterKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		highest, scanErr := highestStoredLegacyID(ctx, tx)
		if scanErr != nil {
			return 0, scanErr
		}
		return highest + 1, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read legacy id counter: %w", err)
	}
	next, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("legacy id counter must be an integer: %q", raw)
	}
	if next < 1 {
		return 0, fmt.Errorf("legacy id counter must be positive: %d", next)
	}
	return next, nil
}

// highestStoredLegacyID scans the stored certificate payloads once and returns
// the highest valid payload.legacy_id. Records without a legacy id are ignored.
func highestStoredLegacyID(ctx context.Context, tx *sql.Tx) (int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT payload FROM certificates")
	if err != nil {
		return 0, fmt.Errorf("scan stored legacy ids: %w", err)
	}
	defer rows.Close()
	var highest int64
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, fmt.Errorf("scan stored legacy ids: %w", err)
		}
		var payload certshard.Payload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return 0, fmt.Errorf("scan stored legacy ids: decode payload: %w", err)
		}
		id, err := legacyIDFromPayload(payload)
		if err != nil {
			return 0, fmt.Errorf("scan stored legacy ids: %w", err)
		}
		if id != nil && *id > highest {
			highest = *id
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("scan stored legacy ids: %w", err)
	}
	return highest, nil
}
