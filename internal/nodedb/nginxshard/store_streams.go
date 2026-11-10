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

// streamColumns is the projection shared by every stream query.
const streamColumns = "uid, path, namespace_uid, advanced, remote_enabled, sync_node_ids, payload, created_at, updated_at, version"

// emptyPayload is the JSON payload of a record that has no non-queried node
// field yet. The column stays for additive forward compatibility.
const emptyPayload = "{}"

// scanStream reads one full stream projection.
func scanStream(scanner rowScanner) (Stream, error) {
	var (
		stream               Stream
		advanced, remote     int
		syncNodeIDs, payload string
		createdAt, updatedAt string
	)
	if err := scanner.Scan(
		&stream.UID, &stream.Path, &stream.NamespaceUID, &advanced, &remote,
		&syncNodeIDs, &payload, &createdAt, &updatedAt, &stream.Version,
	); err != nil {
		return Stream{}, err
	}
	stream.Advanced = advanced != 0
	stream.RemoteEnabled = remote != 0
	if err := json.Unmarshal([]byte(syncNodeIDs), &stream.SyncNodeIDs); err != nil {
		return Stream{}, fmt.Errorf("nginxshard: decode stream sync_node_ids: %w", err)
	}
	stream.SyncNodeIDs = normalizeNodeIDs(stream.SyncNodeIDs)
	created, err := parseTime(createdAt)
	if err != nil {
		return Stream{}, err
	}
	updated, err := parseTime(updatedAt)
	if err != nil {
		return Stream{}, err
	}
	stream.CreatedAt = created
	stream.UpdatedAt = updated
	return stream, nil
}

// validateStream enforces the required stream fields.
func validateStream(stream Stream) error {
	if strings.TrimSpace(stream.Path) == "" {
		return fmt.Errorf("%w: stream path is required", ErrInvalidRecord)
	}
	if strings.ContainsRune(stream.Path, 0) {
		return fmt.Errorf("%w: stream path contains a NUL byte", ErrInvalidRecord)
	}
	return nil
}

// CreateStream creates a stream record. An empty UID generates a new UUID and
// the store sets the timestamps and the initial version.
func (s *Store) CreateStream(ctx context.Context, stream Stream) (Stream, error) {
	uid, err := resolveUID(stream.UID)
	if err != nil {
		return Stream{}, err
	}
	stream.UID = uid
	if err := validateStream(stream); err != nil {
		return Stream{}, err
	}
	stream.NamespaceUID = normalizeNamespaceUID(stream.NamespaceUID)
	stream.SyncNodeIDs = normalizeNodeIDs(stream.SyncNodeIDs)
	syncNodeIDs, err := marshalNodeIDs(stream.SyncNodeIDs)
	if err != nil {
		return Stream{}, err
	}
	now := s.nowTime()
	stream.Version = 1
	stream.CreatedAt = now
	stream.UpdatedAt = now
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := ensureStreamUIDFree(ctx, tx, stream.UID); err != nil {
			return err
		}
		if err := ensureStreamPathFree(ctx, tx, stream.Path, stream.UID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO streams (`+streamColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			stream.UID, stream.Path, stream.NamespaceUID, boolInt(stream.Advanced), boolInt(stream.RemoteEnabled),
			syncNodeIDs, emptyPayload, formatTime(stream.CreatedAt), formatTime(stream.UpdatedAt), stream.Version)
		return err
	})
	if err != nil {
		return Stream{}, fmt.Errorf("nginxshard: create stream: %w", err)
	}
	return stream, nil
}

// GetStream returns the stream with uid.
func (s *Store) GetStream(ctx context.Context, uid string) (Stream, error) {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return Stream{}, err
	}
	stream, err := scanStream(s.db.SQL().QueryRowContext(ctx,
		"SELECT "+streamColumns+" FROM streams WHERE uid = ?", normalized))
	if errors.Is(err, sql.ErrNoRows) {
		return Stream{}, fmt.Errorf("%w: stream %s", ErrNotFound, normalized)
	}
	if err != nil {
		return Stream{}, fmt.Errorf("nginxshard: get stream: %w", err)
	}
	return stream, nil
}

// UpdateStream replaces the fields of an existing stream. The record's Version
// is the optimistic guard.
func (s *Store) UpdateStream(ctx context.Context, stream Stream) (Stream, error) {
	uid, err := normalizeUID(stream.UID)
	if err != nil {
		return Stream{}, err
	}
	if stream.Version == 0 {
		return Stream{}, fmt.Errorf("%w: stream update requires a positive version", ErrInvalidRecord)
	}
	if err := validateStream(stream); err != nil {
		return Stream{}, err
	}
	stream.UID = uid
	stream.NamespaceUID = normalizeNamespaceUID(stream.NamespaceUID)
	stream.SyncNodeIDs = normalizeNodeIDs(stream.SyncNodeIDs)
	syncNodeIDs, err := marshalNodeIDs(stream.SyncNodeIDs)
	if err != nil {
		return Stream{}, err
	}
	now := s.nowTime()
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM streams WHERE uid = ?", uid).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: stream %s", ErrNotFound, uid)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read stream version: %w", err)
		}
		if current != stream.Version {
			return fmt.Errorf("%w: stream %s has version %d, expected %d", ErrVersionConflict, uid, current, stream.Version)
		}
		if err := ensureStreamPathFree(ctx, tx, stream.Path, uid); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx,
			`UPDATE streams SET path = ?, namespace_uid = ?, advanced = ?, remote_enabled = ?, sync_node_ids = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ? AND version = ?`,
			stream.Path, stream.NamespaceUID, boolInt(stream.Advanced), boolInt(stream.RemoteEnabled),
			syncNodeIDs, emptyPayload, formatTime(now), uid, stream.Version)
		if err != nil {
			return fmt.Errorf("nginxshard: update stream: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("nginxshard: update stream: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: stream %s", ErrVersionConflict, uid)
		}
		return nil
	})
	if err != nil {
		return Stream{}, err
	}
	return s.GetStream(ctx, uid)
}

// DeleteStream removes the stream with uid. A non-nil ifVersion is the
// optimistic guard.
func (s *Store) DeleteStream(ctx context.Context, uid string, ifVersion *uint64) error {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM streams WHERE uid = ?", normalized).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: stream %s", ErrNotFound, normalized)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read stream version: %w", err)
		}
		if ifVersion != nil && current != *ifVersion {
			return fmt.Errorf("%w: stream %s has version %d, expected %d", ErrVersionConflict, normalized, current, *ifVersion)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM streams WHERE uid = ?", normalized); err != nil {
			return fmt.Errorf("nginxshard: delete stream: %w", err)
		}
		return nil
	})
}

// ListStreams returns one page of streams ordered by path.
func (s *Store) ListStreams(ctx context.Context, options StreamListOptions) (Page[Stream], error) {
	builder, err := streamFilter(options)
	if err != nil {
		return Page[Stream]{}, err
	}
	if options.Cursor != "" {
		cursor, err := decodeCursor(options.Cursor)
		if err != nil {
			return Page[Stream]{}, err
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
		"SELECT "+streamColumns+" FROM streams"+builder.clause()+" ORDER BY path "+direction+" LIMIT ?", args...)
	if err != nil {
		return Page[Stream]{}, fmt.Errorf("nginxshard: list streams: %w", err)
	}
	defer rows.Close()
	page := Page[Stream]{Items: make([]Stream, 0, limit)}
	for rows.Next() {
		stream, err := scanStream(rows)
		if err != nil {
			return Page[Stream]{}, fmt.Errorf("nginxshard: scan stream: %w", err)
		}
		page.Items = append(page.Items, stream)
	}
	if err := rows.Err(); err != nil {
		return Page[Stream]{}, fmt.Errorf("nginxshard: list streams: %w", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = encodeCursor(page.Items[limit-1].Path)
	}
	return page, nil
}

// CountStreams returns the number of streams matching options.
func (s *Store) CountStreams(ctx context.Context, options StreamListOptions) (int64, error) {
	builder, err := streamFilter(options)
	if err != nil {
		return 0, err
	}
	var count int64
	if err := s.db.SQL().QueryRowContext(ctx,
		"SELECT count(*) FROM streams"+builder.clause(), builder.args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("nginxshard: count streams: %w", err)
	}
	return count, nil
}

// streamFilter builds the shared stream conditions.
func streamFilter(options StreamListOptions) (*whereBuilder, error) {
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

// ensureStreamUIDFree rejects a uid that a different stream already uses.
func ensureStreamUIDFree(ctx context.Context, tx *sql.Tx, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM streams WHERE uid = ?", uid).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check stream uid: %w", err)
	default:
		return fmt.Errorf("%w: stream uid %s", ErrDuplicate, uid)
	}
}

// ensureStreamPathFree rejects a path that another stream already uses.
func ensureStreamPathFree(ctx context.Context, tx *sql.Tx, path, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM streams WHERE path = ?", path).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check stream path: %w", err)
	case existing != uid:
		return fmt.Errorf("%w: stream path %q", ErrDuplicate, path)
	default:
		return nil
	}
}
