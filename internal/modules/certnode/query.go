package certnode

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// ListQuery selects one page of certificate records for certs.list.
type ListQuery struct {
	// UID, when set, returns exactly that record and ignores the other filters.
	UID string `json:"uid,omitempty"`
	// LegacyID filters records by the transitional integer id in
	// payload.legacy_id. The shard has no legacy_id column, so the filter is
	// applied after reading the matching records.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// Filename filters records by their configuration filename.
	Filename string `json:"filename,omitempty"`
	// NameLike filters records whose name contains the value.
	NameLike string `json:"name_like,omitempty"`
	// Status filters records by their last issuance status.
	Status string `json:"status,omitempty"`
	// AutoCert filters records by the auto-cert state.
	AutoCert *int `json:"auto_cert,omitempty"`
	// IssueNodeID filters records by their issuance node.
	IssueNodeID *uint64 `json:"issue_node_id,omitempty"`
	// OrderBy is "uid" (default) or "name".
	OrderBy string `json:"order_by,omitempty"`
	// Desc reverses the stable order.
	Desc bool `json:"desc,omitempty"`
	// Limit is the page size; zero uses the storage contract default.
	Limit int `json:"limit,omitempty"`
	// Offset is the number of skipped records.
	Offset int `json:"offset,omitempty"`
}

// Options renders the shard list options.
func (q ListQuery) Options() certshard.ListOptions {
	return certshard.ListOptions{
		Filters: certshard.Filters{
			NameLike:    strings.TrimSpace(q.NameLike),
			Filename:    strings.TrimSpace(q.Filename),
			Status:      strings.TrimSpace(q.Status),
			AutoCert:    q.AutoCert,
			IssueNodeID: q.IssueNodeID,
		},
		OrderBy: q.OrderBy,
		Desc:    q.Desc,
		Limit:   q.Limit,
		Offset:  q.Offset,
	}
}

// GetQuery selects one certificate record for certs.get.
type GetQuery struct {
	// UID is the external identity and wins over the other lookup keys.
	UID string `json:"uid,omitempty"`
	// Filename is the fallback lookup key when UID is empty.
	Filename string `json:"filename,omitempty"`
	// LegacyID is the last-resort lookup key: the transitional integer id
	// stored in payload.legacy_id.
	LegacyID *int64 `json:"legacy_id,omitempty"`
}

// PathQuery selects one certificate record for certs.get_by_path.
type PathQuery struct {
	// Path is the ssl_certificate file path configured on the record. The
	// lookup is an exact match, like the controller certificate table read it
	// replaces.
	Path string `json:"path"`
}

// CodeCertificateNotFound is the stable error code of a not-found
// certs.get_by_path result. It lets a controller reader tell a missing record
// from a module failure and fall back to the directory-name pairing.
const CodeCertificateNotFound = "certificate_not_found"

// DeleteQuery selects one certificate record for certs.delete.
type DeleteQuery struct {
	// UID is the external identity.
	UID string `json:"uid,omitempty"`
	// Filename is the fallback lookup key when UID is empty.
	Filename string `json:"filename,omitempty"`
	// IfVersion is the optional optimistic version guard.
	IfVersion *uint64 `json:"if_version,omitempty"`
}

// List returns one page of certificate records together with their legacy id.
// The returned slice is never nil. No record carries certificate material.
func (n *Node) List(ctx context.Context, query ListQuery) ([]CertView, error) {
	if uid := strings.TrimSpace(query.UID); uid != "" {
		cert, err := n.store.Get(ctx, uid)
		if err != nil {
			return nil, err
		}
		view, err := newCertView(cert)
		if err != nil {
			return nil, err
		}
		return []CertView{view}, nil
	}
	if query.LegacyID != nil {
		return n.listByLegacyID(ctx, query)
	}
	certs, err := n.store.List(ctx, query.Options())
	if err != nil {
		return nil, err
	}
	views := make([]CertView, 0, len(certs))
	for _, cert := range certs {
		view, err := newCertView(cert)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

// listByLegacyID filters records by payload.legacy_id. The shard cannot filter
// on a payload key, so every record matching the remaining filters is read and
// the page offset and limit are applied after the payload filter.
func (n *Node) listByLegacyID(ctx context.Context, query ListQuery) ([]CertView, error) {
	const pageSize = 500
	limit := normalizedPageLimit(query.Limit)
	offset := query.Offset
	if offset < 0 {
		offset = 0
	}
	matches := make([]CertView, 0)
	for pageOffset := 0; pageOffset <= pageSize*99; pageOffset += pageSize {
		options := query.Options()
		options.Limit = pageSize
		options.Offset = pageOffset
		page, err := n.store.List(ctx, options)
		if err != nil {
			return nil, err
		}
		for _, cert := range page {
			legacy, err := LegacyID(cert)
			if err != nil {
				return nil, fmt.Errorf("certificate %s: %w", cert.UID, err)
			}
			if legacy == nil || *legacy != *query.LegacyID {
				continue
			}
			view, err := newCertView(cert)
			if err != nil {
				return nil, err
			}
			matches = append(matches, view)
		}
		if len(page) < pageSize {
			break
		}
	}
	if offset >= len(matches) {
		return []CertView{}, nil
	}
	end := offset + limit
	if end > len(matches) {
		end = len(matches)
	}
	return matches[offset:end], nil
}

// getByLegacyID returns the first record (in uid order) whose payload carries
// the legacy id.
func (n *Node) getByLegacyID(ctx context.Context, legacyID int64) (CertView, error) {
	matches, err := n.listByLegacyID(ctx, ListQuery{LegacyID: &legacyID, Limit: 1})
	if err != nil {
		return CertView{}, err
	}
	if len(matches) == 0 {
		return CertView{}, fmt.Errorf("%w: legacy_id %d", certshard.ErrNotFound, legacyID)
	}
	return matches[0], nil
}

// Get returns one certificate record by uid, by filename when the uid is empty,
// or by legacy id when both are empty.
func (n *Node) Get(ctx context.Context, query GetQuery) (CertView, error) {
	if uid := strings.TrimSpace(query.UID); uid != "" {
		cert, err := n.store.Get(ctx, uid)
		if err != nil {
			return CertView{}, err
		}
		return newCertView(cert)
	}
	if filename := strings.TrimSpace(query.Filename); filename != "" {
		uid, err := n.uidByFilename(ctx, filename)
		if err != nil {
			return CertView{}, err
		}
		cert, err := n.store.Get(ctx, uid)
		if err != nil {
			return CertView{}, err
		}
		return newCertView(cert)
	}
	if query.LegacyID != nil {
		return n.getByLegacyID(ctx, *query.LegacyID)
	}
	return CertView{}, errors.New("params.uid, params.filename or params.legacy_id is required")
}

// IsNotFound reports whether err means the node holds no matching certificate
// record. It unwraps the certshard not-found sentinel the queries return.
func IsNotFound(err error) bool {
	return errors.Is(err, certshard.ErrNotFound)
}

// GetByPath returns the newest certificate record configured for an
// ssl_certificate path. The newest updated_at wins and the uid descending
// breaks a tie, so a controller reader can pair certificate and key directives
// with the record the configuration was last written for.
func (n *Node) GetByPath(ctx context.Context, query PathQuery) (CertView, error) {
	path := strings.TrimSpace(query.Path)
	if path == "" {
		return CertView{}, errors.New("params.path is required")
	}
	uid, err := n.uidByCertificatePath(ctx, path)
	if err != nil {
		return CertView{}, err
	}
	cert, err := n.store.Get(ctx, uid)
	if err != nil {
		return CertView{}, err
	}
	return newCertView(cert)
}

// uidByCertificatePath returns the uid of the newest record configured for the
// certificate path. The shard list contract has no path filter and no
// updated_at ordering, so the lookup reads the matching uid from the
// certificate table directly and loads the record itself through the store, so
// payload and file metadata stay on the store read path. updated_at is stored
// as an RFC 3339 UTC string, so its lexical order is its chronological order.
func (n *Node) uidByCertificatePath(ctx context.Context, path string) (string, error) {
	var uid string
	err := n.store.DB().SQL().QueryRowContext(ctx,
		"SELECT uid FROM certificates WHERE ssl_certificate_path = ? ORDER BY updated_at DESC, uid DESC LIMIT 1",
		path).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: ssl_certificate_path %q", certshard.ErrNotFound, path)
	}
	if err != nil {
		return "", fmt.Errorf("read certificate record of ssl_certificate_path %q: %w", path, err)
	}
	return uid, nil
}

// MaterialStatus is the material probe certs.material_status returns. It never
// decrypts or returns the sealed material: the caller only learns whether the
// node record holds any and can compare the certificate fingerprint.
type MaterialStatus struct {
	// UID is the normalized record identity.
	UID string `json:"uid"`
	// Fingerprint is the certificate fingerprint stored on the record.
	Fingerprint string `json:"fingerprint"`
	// HasMaterial reports whether the record carries sealed material.
	HasMaterial bool `json:"has_material"`
}

// MaterialStatus reports whether one record carries sealed material without
// opening it. The controller uses it to decide whether it still has to migrate
// the certificate resource to the owning node before a renewal.
func (n *Node) MaterialStatus(ctx context.Context, query GetQuery) (MaterialStatus, error) {
	view, err := n.Get(ctx, query)
	if err != nil {
		return MaterialStatus{}, err
	}
	var sealed string
	if err := n.store.DB().SQL().QueryRowContext(ctx, "SELECT sealed_material FROM certificates WHERE uid = ?", view.UID).Scan(&sealed); err != nil {
		return MaterialStatus{}, fmt.Errorf("read certificate material state %s: %w", view.UID, err)
	}
	return MaterialStatus{
		UID:         view.UID,
		Fingerprint: view.Fingerprint,
		HasMaterial: strings.TrimSpace(sealed) != "",
	}, nil
}

// normalizedPageLimit applies the storage contract page bounds without
// importing the storage API into the node module.
func normalizedPageLimit(limit int) int {
	const (
		defaultLimit = 100
		maxLimit     = 500
	)
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

// Delete removes one certificate record and its file metadata. It resolves the
// uid from the query and returns the normalized uid that was deleted.
func (n *Node) Delete(ctx context.Context, query DeleteQuery) (string, error) {
	uid := strings.TrimSpace(query.UID)
	if uid == "" && strings.TrimSpace(query.Filename) != "" {
		resolved, err := n.uidByFilename(ctx, query.Filename)
		if err != nil {
			return "", err
		}
		uid = resolved
	}
	if uid == "" {
		return "", errors.New("params.uid or params.filename is required")
	}
	normalized, err := certshard.NormalizeUID(uid)
	if err != nil {
		return "", err
	}
	if err := n.store.Delete(ctx, normalized, query.IfVersion); err != nil {
		return "", err
	}
	return normalized, nil
}

// DecodeParams re-encodes the action parameter map into a typed value. Unknown
// keys such as node_key and sealer_key are ignored, so one parameter map can
// carry both the database configuration and the action payload.
func DecodeParams(params map[string]any, out any) error {
	if out == nil {
		return errors.New("decode params: output is nil")
	}
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encode action params: %w", err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode action params: %w", err)
	}
	return nil
}
