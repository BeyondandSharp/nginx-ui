package certnode

import (
	"context"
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
	// UID is the external identity.
	UID string `json:"uid,omitempty"`
	// Filename is the fallback lookup key when UID is empty.
	Filename string `json:"filename,omitempty"`
}

// DeleteQuery selects one certificate record for certs.delete.
type DeleteQuery struct {
	// UID is the external identity.
	UID string `json:"uid,omitempty"`
	// Filename is the fallback lookup key when UID is empty.
	Filename string `json:"filename,omitempty"`
	// IfVersion is the optional optimistic version guard.
	IfVersion *uint64 `json:"if_version,omitempty"`
}

// List returns one page of certificate records. The returned slice is never
// nil. No record carries certificate material.
func (n *Node) List(ctx context.Context, query ListQuery) ([]certshard.Cert, error) {
	if uid := strings.TrimSpace(query.UID); uid != "" {
		cert, err := n.store.Get(ctx, uid)
		if err != nil {
			return nil, err
		}
		return []certshard.Cert{cert}, nil
	}
	certs, err := n.store.List(ctx, query.Options())
	if err != nil {
		return nil, err
	}
	if certs == nil {
		return []certshard.Cert{}, nil
	}
	return certs, nil
}

// Get returns one certificate record by uid, or by filename when the uid is
// empty.
func (n *Node) Get(ctx context.Context, query GetQuery) (certshard.Cert, error) {
	if uid := strings.TrimSpace(query.UID); uid != "" {
		return n.store.Get(ctx, uid)
	}
	if filename := strings.TrimSpace(query.Filename); filename != "" {
		uid, err := n.uidByFilename(ctx, filename)
		if err != nil {
			return certshard.Cert{}, err
		}
		return n.store.Get(ctx, uid)
	}
	return certshard.Cert{}, errors.New("params.uid or params.filename is required")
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
