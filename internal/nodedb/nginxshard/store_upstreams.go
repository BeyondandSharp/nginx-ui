package nginxshard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// upstreamConfigColumns is the projection shared by every upstream query.
const upstreamConfigColumns = "uid, socket, enabled, payload, created_at, updated_at, version"

// scanUpstreamConfig reads one full upstream config projection.
func scanUpstreamConfig(scanner rowScanner) (UpstreamConfig, error) {
	var (
		config               UpstreamConfig
		enabled              int
		payload              string
		createdAt, updatedAt string
	)
	if err := scanner.Scan(
		&config.UID, &config.Socket, &enabled, &payload,
		&createdAt, &updatedAt, &config.Version,
	); err != nil {
		return UpstreamConfig{}, err
	}
	config.Enabled = enabled != 0
	created, err := parseTime(createdAt)
	if err != nil {
		return UpstreamConfig{}, err
	}
	updated, err := parseTime(updatedAt)
	if err != nil {
		return UpstreamConfig{}, err
	}
	config.CreatedAt = created
	config.UpdatedAt = updated
	return config, nil
}

// validateUpstreamConfig enforces the required upstream fields.
func validateUpstreamConfig(config UpstreamConfig) error {
	if strings.TrimSpace(config.Socket) == "" {
		return fmt.Errorf("%w: upstream socket is required", ErrInvalidRecord)
	}
	if strings.ContainsRune(config.Socket, 0) {
		return fmt.Errorf("%w: upstream socket contains a NUL byte", ErrInvalidRecord)
	}
	return nil
}

// CreateUpstreamConfig creates an upstream config record. An empty UID
// generates a new UUID and the store sets the timestamps and initial version.
func (s *Store) CreateUpstreamConfig(ctx context.Context, config UpstreamConfig) (UpstreamConfig, error) {
	uid, err := resolveUID(config.UID)
	if err != nil {
		return UpstreamConfig{}, err
	}
	config.UID = uid
	if err := validateUpstreamConfig(config); err != nil {
		return UpstreamConfig{}, err
	}
	now := s.nowTime()
	config.Version = 1
	config.CreatedAt = now
	config.UpdatedAt = now
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := ensureUpstreamConfigUIDFree(ctx, tx, config.UID); err != nil {
			return err
		}
		if err := ensureUpstreamConfigSocketFree(ctx, tx, config.Socket, config.UID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO upstream_configs (`+upstreamConfigColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			config.UID, config.Socket, boolInt(config.Enabled), emptyPayload,
			formatTime(config.CreatedAt), formatTime(config.UpdatedAt), config.Version)
		return err
	})
	if err != nil {
		return UpstreamConfig{}, fmt.Errorf("nginxshard: create upstream config: %w", err)
	}
	return config, nil
}

// GetUpstreamConfig returns the upstream config with uid.
func (s *Store) GetUpstreamConfig(ctx context.Context, uid string) (UpstreamConfig, error) {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return UpstreamConfig{}, err
	}
	config, err := scanUpstreamConfig(s.db.SQL().QueryRowContext(ctx,
		"SELECT "+upstreamConfigColumns+" FROM upstream_configs WHERE uid = ?", normalized))
	if errors.Is(err, sql.ErrNoRows) {
		return UpstreamConfig{}, fmt.Errorf("%w: upstream config %s", ErrNotFound, normalized)
	}
	if err != nil {
		return UpstreamConfig{}, fmt.Errorf("nginxshard: get upstream config: %w", err)
	}
	return config, nil
}

// UpdateUpstreamConfig replaces the fields of an existing upstream config. The
// record's Version is the optimistic guard.
func (s *Store) UpdateUpstreamConfig(ctx context.Context, config UpstreamConfig) (UpstreamConfig, error) {
	uid, err := normalizeUID(config.UID)
	if err != nil {
		return UpstreamConfig{}, err
	}
	if config.Version == 0 {
		return UpstreamConfig{}, fmt.Errorf("%w: upstream config update requires a positive version", ErrInvalidRecord)
	}
	if err := validateUpstreamConfig(config); err != nil {
		return UpstreamConfig{}, err
	}
	config.UID = uid
	now := s.nowTime()
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM upstream_configs WHERE uid = ?", uid).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: upstream config %s", ErrNotFound, uid)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read upstream config version: %w", err)
		}
		if current != config.Version {
			return fmt.Errorf("%w: upstream config %s has version %d, expected %d", ErrVersionConflict, uid, current, config.Version)
		}
		if err := ensureUpstreamConfigSocketFree(ctx, tx, config.Socket, uid); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx,
			`UPDATE upstream_configs SET socket = ?, enabled = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ? AND version = ?`,
			config.Socket, boolInt(config.Enabled), emptyPayload, formatTime(now), uid, config.Version)
		if err != nil {
			return fmt.Errorf("nginxshard: update upstream config: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("nginxshard: update upstream config: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: upstream config %s", ErrVersionConflict, uid)
		}
		return nil
	})
	if err != nil {
		return UpstreamConfig{}, err
	}
	return s.GetUpstreamConfig(ctx, uid)
}

// DeleteUpstreamConfig removes the upstream config with uid. A non-nil
// ifVersion is the optimistic guard.
func (s *Store) DeleteUpstreamConfig(ctx context.Context, uid string, ifVersion *uint64) error {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM upstream_configs WHERE uid = ?", normalized).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: upstream config %s", ErrNotFound, normalized)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read upstream config version: %w", err)
		}
		if ifVersion != nil && current != *ifVersion {
			return fmt.Errorf("%w: upstream config %s has version %d, expected %d", ErrVersionConflict, normalized, current, *ifVersion)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM upstream_configs WHERE uid = ?", normalized); err != nil {
			return fmt.Errorf("nginxshard: delete upstream config: %w", err)
		}
		return nil
	})
}

// ListUpstreamConfigs returns one page of upstream configs ordered by socket.
func (s *Store) ListUpstreamConfigs(ctx context.Context, options UpstreamConfigListOptions) (Page[UpstreamConfig], error) {
	builder, err := upstreamConfigFilter(options)
	if err != nil {
		return Page[UpstreamConfig]{}, err
	}
	if options.Cursor != "" {
		cursor, err := decodeCursor(options.Cursor)
		if err != nil {
			return Page[UpstreamConfig]{}, err
		}
		if options.Descending {
			builder.add("socket < ?", cursor)
		} else {
			builder.add("socket > ?", cursor)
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
		"SELECT "+upstreamConfigColumns+" FROM upstream_configs"+builder.clause()+" ORDER BY socket "+direction+" LIMIT ?", args...)
	if err != nil {
		return Page[UpstreamConfig]{}, fmt.Errorf("nginxshard: list upstream configs: %w", err)
	}
	defer rows.Close()
	page := Page[UpstreamConfig]{Items: make([]UpstreamConfig, 0, limit)}
	for rows.Next() {
		config, err := scanUpstreamConfig(rows)
		if err != nil {
			return Page[UpstreamConfig]{}, fmt.Errorf("nginxshard: scan upstream config: %w", err)
		}
		page.Items = append(page.Items, config)
	}
	if err := rows.Err(); err != nil {
		return Page[UpstreamConfig]{}, fmt.Errorf("nginxshard: list upstream configs: %w", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = encodeCursor(page.Items[limit-1].Socket)
	}
	return page, nil
}

// CountUpstreamConfigs returns the number of upstream configs matching options.
func (s *Store) CountUpstreamConfigs(ctx context.Context, options UpstreamConfigListOptions) (int64, error) {
	builder, err := upstreamConfigFilter(options)
	if err != nil {
		return 0, err
	}
	var count int64
	if err := s.db.SQL().QueryRowContext(ctx,
		"SELECT count(*) FROM upstream_configs"+builder.clause(), builder.args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("nginxshard: count upstream configs: %w", err)
	}
	return count, nil
}

// upstreamConfigFilter builds the shared upstream config conditions.
func upstreamConfigFilter(options UpstreamConfigListOptions) (*whereBuilder, error) {
	builder := &whereBuilder{}
	if options.UID != "" {
		uid, err := normalizeUID(options.UID)
		if err != nil {
			return nil, err
		}
		builder.add("uid = ?", uid)
	}
	if options.Enabled != nil {
		builder.add("enabled = ?", boolInt(*options.Enabled))
	}
	if options.SocketLike != "" {
		builder.add("socket LIKE ?", likePattern(options.SocketLike))
	}
	return builder, nil
}

// ensureUpstreamConfigUIDFree rejects a uid that another config already uses.
func ensureUpstreamConfigUIDFree(ctx context.Context, tx *sql.Tx, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM upstream_configs WHERE uid = ?", uid).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check upstream config uid: %w", err)
	default:
		return fmt.Errorf("%w: upstream config uid %s", ErrDuplicate, uid)
	}
}

// ensureUpstreamConfigSocketFree rejects a socket that another config uses.
func ensureUpstreamConfigSocketFree(ctx context.Context, tx *sql.Tx, socket, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM upstream_configs WHERE socket = ?", socket).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check upstream config socket: %w", err)
	case existing != uid:
		return fmt.Errorf("%w: upstream socket %q", ErrDuplicate, socket)
	default:
		return nil
	}
}
