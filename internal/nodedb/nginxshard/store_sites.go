package nginxshard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// siteColumns is the projection shared by every site query.
const siteColumns = "uid, path, namespace_uid, advanced, remote_enabled, managed_by, sync_node_ids, payload, created_at, updated_at, version"

// sitePayload is the JSON column of a site row. Description is the only
// non-queried node-owned field today.
type sitePayload struct {
	Description string `json:"description,omitempty"`
}

// rowScanner is implemented by *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// boolInt renders a bool for an INTEGER column.
func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// scanSite reads one full site projection.
func scanSite(scanner rowScanner) (Site, error) {
	var (
		site                 Site
		advanced, remote     int
		syncNodeIDs, payload string
		createdAt, updatedAt string
	)
	if err := scanner.Scan(
		&site.UID, &site.Path, &site.NamespaceUID, &advanced, &remote,
		&site.ManagedBy, &syncNodeIDs, &payload, &createdAt, &updatedAt, &site.Version,
	); err != nil {
		return Site{}, err
	}
	site.Advanced = advanced != 0
	site.RemoteEnabled = remote != 0
	if err := json.Unmarshal([]byte(syncNodeIDs), &site.SyncNodeIDs); err != nil {
		return Site{}, fmt.Errorf("nginxshard: decode site sync_node_ids: %w", err)
	}
	site.SyncNodeIDs = normalizeNodeIDs(site.SyncNodeIDs)
	var extra sitePayload
	if strings.TrimSpace(payload) != "" {
		if err := json.Unmarshal([]byte(payload), &extra); err != nil {
			return Site{}, fmt.Errorf("nginxshard: decode site payload: %w", err)
		}
	}
	site.Description = extra.Description
	created, err := parseTime(createdAt)
	if err != nil {
		return Site{}, err
	}
	updated, err := parseTime(updatedAt)
	if err != nil {
		return Site{}, err
	}
	site.CreatedAt = created
	site.UpdatedAt = updated
	return site, nil
}

// marshalSitePayload encodes the site JSON payload column.
func marshalSitePayload(site Site) (string, error) {
	encoded, err := json.Marshal(sitePayload{Description: site.Description})
	if err != nil {
		return "", fmt.Errorf("nginxshard: encode site payload: %w", err)
	}
	return string(encoded), nil
}

// validateSite enforces the required site fields.
func validateSite(site Site) error {
	if strings.TrimSpace(site.Path) == "" {
		return fmt.Errorf("%w: site path is required", ErrInvalidRecord)
	}
	if strings.ContainsRune(site.Path, 0) {
		return fmt.Errorf("%w: site path contains a NUL byte", ErrInvalidRecord)
	}
	return nil
}

// CreateSite creates a site record. An empty UID generates a new UUID and the
// store sets the timestamps and the initial version.
func (s *Store) CreateSite(ctx context.Context, site Site) (Site, error) {
	uid, err := resolveUID(site.UID)
	if err != nil {
		return Site{}, err
	}
	site.UID = uid
	if err := validateSite(site); err != nil {
		return Site{}, err
	}
	site.NamespaceUID = normalizeNamespaceUID(site.NamespaceUID)
	site.SyncNodeIDs = normalizeNodeIDs(site.SyncNodeIDs)
	syncNodeIDs, err := marshalNodeIDs(site.SyncNodeIDs)
	if err != nil {
		return Site{}, err
	}
	payload, err := marshalSitePayload(site)
	if err != nil {
		return Site{}, err
	}
	now := s.nowTime()
	site.Version = 1
	site.CreatedAt = now
	site.UpdatedAt = now
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := ensureSiteUIDFree(ctx, tx, site.UID); err != nil {
			return err
		}
		if err := ensureSitePathFree(ctx, tx, site.Path, site.UID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO sites (`+siteColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			site.UID, site.Path, site.NamespaceUID, boolInt(site.Advanced), boolInt(site.RemoteEnabled),
			site.ManagedBy, syncNodeIDs, payload, formatTime(site.CreatedAt), formatTime(site.UpdatedAt), site.Version)
		return err
	})
	if err != nil {
		return Site{}, fmt.Errorf("nginxshard: create site: %w", err)
	}
	return site, nil
}

// GetSite returns the site with uid.
func (s *Store) GetSite(ctx context.Context, uid string) (Site, error) {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return Site{}, err
	}
	site, err := scanSite(s.db.SQL().QueryRowContext(ctx,
		"SELECT "+siteColumns+" FROM sites WHERE uid = ?", normalized))
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, fmt.Errorf("%w: site %s", ErrNotFound, normalized)
	}
	if err != nil {
		return Site{}, fmt.Errorf("nginxshard: get site: %w", err)
	}
	return site, nil
}

// UpdateSite replaces the fields of an existing site. The record's Version is
// the optimistic guard: a stale value returns ErrVersionConflict and a missing
// uid returns ErrNotFound.
func (s *Store) UpdateSite(ctx context.Context, site Site) (Site, error) {
	uid, err := normalizeUID(site.UID)
	if err != nil {
		return Site{}, err
	}
	if site.Version == 0 {
		return Site{}, fmt.Errorf("%w: site update requires a positive version", ErrInvalidRecord)
	}
	if err := validateSite(site); err != nil {
		return Site{}, err
	}
	site.UID = uid
	site.NamespaceUID = normalizeNamespaceUID(site.NamespaceUID)
	site.SyncNodeIDs = normalizeNodeIDs(site.SyncNodeIDs)
	syncNodeIDs, err := marshalNodeIDs(site.SyncNodeIDs)
	if err != nil {
		return Site{}, err
	}
	payload, err := marshalSitePayload(site)
	if err != nil {
		return Site{}, err
	}
	now := s.nowTime()
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM sites WHERE uid = ?", uid).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: site %s", ErrNotFound, uid)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read site version: %w", err)
		}
		if current != site.Version {
			return fmt.Errorf("%w: site %s has version %d, expected %d", ErrVersionConflict, uid, current, site.Version)
		}
		if err := ensureSitePathFree(ctx, tx, site.Path, uid); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx,
			`UPDATE sites SET path = ?, namespace_uid = ?, advanced = ?, remote_enabled = ?, managed_by = ?, sync_node_ids = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ? AND version = ?`,
			site.Path, site.NamespaceUID, boolInt(site.Advanced), boolInt(site.RemoteEnabled),
			site.ManagedBy, syncNodeIDs, payload, formatTime(now), uid, site.Version)
		if err != nil {
			return fmt.Errorf("nginxshard: update site: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("nginxshard: update site: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: site %s", ErrVersionConflict, uid)
		}
		return nil
	})
	if err != nil {
		return Site{}, err
	}
	return s.GetSite(ctx, uid)
}

// DeleteSite removes the site with uid. A non-nil ifVersion is the optimistic
// guard: a stale value returns ErrVersionConflict and a missing uid returns
// ErrNotFound.
func (s *Store) DeleteSite(ctx context.Context, uid string, ifVersion *uint64) error {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return err
	}
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM sites WHERE uid = ?", normalized).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: site %s", ErrNotFound, normalized)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read site version: %w", err)
		}
		if ifVersion != nil && current != *ifVersion {
			return fmt.Errorf("%w: site %s has version %d, expected %d", ErrVersionConflict, normalized, current, *ifVersion)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sites WHERE uid = ?", normalized); err != nil {
			return fmt.Errorf("nginxshard: delete site: %w", err)
		}
		return nil
	})
	return err
}

// ListSites returns one page of sites ordered by path. The cursor is the last
// path of the previous page.
func (s *Store) ListSites(ctx context.Context, options SiteListOptions) (Page[Site], error) {
	builder, err := siteFilter(options)
	if err != nil {
		return Page[Site]{}, err
	}
	if options.Cursor != "" {
		cursor, err := decodeCursor(options.Cursor)
		if err != nil {
			return Page[Site]{}, err
		}
		if options.Descending {
			builder.add("path < ?", cursor)
		} else {
			builder.add("path > ?", cursor)
		}
	}
	direction := "ASC"
	if options.Descending {
		direction = "DESC"
	}
	limit := storageapi.NormalizeLimit(options.Limit)
	args := make([]any, 0, len(builder.args)+1)
	args = append(args, builder.args...)
	args = append(args, limit+1)
	rows, err := s.db.SQL().QueryContext(ctx,
		"SELECT "+siteColumns+" FROM sites"+builder.clause()+" ORDER BY path "+direction+" LIMIT ?", args...)
	if err != nil {
		return Page[Site]{}, fmt.Errorf("nginxshard: list sites: %w", err)
	}
	defer rows.Close()
	page := Page[Site]{Items: make([]Site, 0, limit)}
	for rows.Next() {
		site, err := scanSite(rows)
		if err != nil {
			return Page[Site]{}, fmt.Errorf("nginxshard: scan site: %w", err)
		}
		page.Items = append(page.Items, site)
	}
	if err := rows.Err(); err != nil {
		return Page[Site]{}, fmt.Errorf("nginxshard: list sites: %w", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = encodeCursor(page.Items[limit-1].Path)
	}
	return page, nil
}

// CountSites returns the number of sites matching options. Pagination fields
// are ignored.
func (s *Store) CountSites(ctx context.Context, options SiteListOptions) (int64, error) {
	builder, err := siteFilter(options)
	if err != nil {
		return 0, err
	}
	var count int64
	if err := s.db.SQL().QueryRowContext(ctx,
		"SELECT count(*) FROM sites"+builder.clause(), builder.args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("nginxshard: count sites: %w", err)
	}
	return count, nil
}

// siteFilter builds the shared site conditions.
func siteFilter(options SiteListOptions) (*whereBuilder, error) {
	builder := &whereBuilder{}
	if options.UID != "" {
		uid, err := normalizeUID(options.UID)
		if err != nil {
			return nil, err
		}
		builder.add("uid = ?", uid)
	}
	if options.NamespaceUID != "" {
		builder.add("namespace_uid = ?", normalizeNamespaceUID(options.NamespaceUID))
	}
	if options.PathLike != "" {
		builder.add("path LIKE ?", likePattern(options.PathLike))
	}
	return builder, nil
}

// ensureSiteUIDFree rejects a uid that a different site already uses.
func ensureSiteUIDFree(ctx context.Context, tx *sql.Tx, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM sites WHERE uid = ?", uid).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check site uid: %w", err)
	default:
		return fmt.Errorf("%w: site uid %s", ErrDuplicate, uid)
	}
}

// ensureSitePathFree rejects a path that another site already uses.
func ensureSitePathFree(ctx context.Context, tx *sql.Tx, path, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM sites WHERE path = ?", path).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check site path: %w", err)
	case existing != uid:
		return fmt.Errorf("%w: site path %q", ErrDuplicate, path)
	default:
		return nil
	}
}
