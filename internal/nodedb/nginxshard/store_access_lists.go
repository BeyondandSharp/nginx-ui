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

// accessListColumns is the projection shared by every access list query.
const accessListColumns = "uid, name, slug, fallback, payload, created_at, updated_at, version"

// accessListPayload is the JSON column of an access list row. The rules stay in
// JSON, matching the controller column the node shard replaces.
type accessListPayload struct {
	Rules []AccessRule `json:"rules"`
}

// scanAccessList reads one full access list projection.
func scanAccessList(scanner rowScanner) (AccessList, error) {
	var (
		list                 AccessList
		payload              string
		createdAt, updatedAt string
	)
	if err := scanner.Scan(
		&list.UID, &list.Name, &list.Slug, &list.Fallback, &payload,
		&createdAt, &updatedAt, &list.Version,
	); err != nil {
		return AccessList{}, err
	}
	var extra accessListPayload
	if strings.TrimSpace(payload) != "" {
		if err := json.Unmarshal([]byte(payload), &extra); err != nil {
			return AccessList{}, fmt.Errorf("nginxshard: decode access list payload: %w", err)
		}
	}
	if extra.Rules == nil {
		extra.Rules = []AccessRule{}
	}
	list.Rules = extra.Rules
	created, err := parseTime(createdAt)
	if err != nil {
		return AccessList{}, err
	}
	updated, err := parseTime(updatedAt)
	if err != nil {
		return AccessList{}, err
	}
	list.CreatedAt = created
	list.UpdatedAt = updated
	return list, nil
}

// marshalAccessListPayload encodes the access list JSON payload column.
func marshalAccessListPayload(list AccessList) (string, error) {
	encoded, err := json.Marshal(accessListPayload{Rules: list.Rules})
	if err != nil {
		return "", fmt.Errorf("nginxshard: encode access list payload: %w", err)
	}
	return string(encoded), nil
}

// normalizeAccessList trims required fields, applies the default fallback and
// canonicalizes every rule. A ref rule carries the referenced list's uid and no
// address; an allow or deny rule carries an address and no reference.
func normalizeAccessList(list *AccessList) error {
	list.Name = strings.TrimSpace(list.Name)
	list.Slug = strings.TrimSpace(list.Slug)
	list.Fallback = strings.TrimSpace(list.Fallback)
	if list.Name == "" {
		return fmt.Errorf("%w: access list name is required", ErrInvalidRecord)
	}
	if list.Slug == "" {
		return fmt.Errorf("%w: access list slug is required", ErrInvalidRecord)
	}
	switch list.Fallback {
	case "":
		list.Fallback = FallbackDeny
	case FallbackDeny, FallbackAllow:
	default:
		return fmt.Errorf("%w: unknown access list fallback %q", ErrInvalidRecord, list.Fallback)
	}
	rules := make([]AccessRule, len(list.Rules))
	for index, rule := range list.Rules {
		rule.Type = strings.TrimSpace(rule.Type)
		switch rule.Type {
		case AccessRuleAllow, AccessRuleDeny:
			rule.RefUID = ""
		case AccessRuleRef:
			if strings.TrimSpace(rule.RefUID) == "" {
				return fmt.Errorf("%w: ref rule %d has no ref_uid", ErrInvalidRecord, index)
			}
			refUID, err := normalizeUID(rule.RefUID)
			if err != nil {
				return err
			}
			rule.RefUID = refUID
			rule.Value = ""
		default:
			return fmt.Errorf("%w: unknown access rule type %q at index %d", ErrInvalidRecord, rule.Type, index)
		}
		rules[index] = rule
	}
	list.Rules = rules
	return nil
}

// CreateAccessList creates an access list record. An empty UID generates a new
// UUID and the store sets the timestamps and the initial version.
func (s *Store) CreateAccessList(ctx context.Context, list AccessList) (AccessList, error) {
	uid, err := resolveUID(list.UID)
	if err != nil {
		return AccessList{}, err
	}
	list.UID = uid
	if err := normalizeAccessList(&list); err != nil {
		return AccessList{}, err
	}
	payload, err := marshalAccessListPayload(list)
	if err != nil {
		return AccessList{}, err
	}
	now := s.nowTime()
	list.Version = 1
	list.CreatedAt = now
	list.UpdatedAt = now
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := ensureAccessListUIDFree(ctx, tx, list.UID); err != nil {
			return err
		}
		if err := ensureAccessListSlugFree(ctx, tx, list.Slug, list.UID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO access_lists (`+accessListColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			list.UID, list.Name, list.Slug, list.Fallback, payload,
			formatTime(list.CreatedAt), formatTime(list.UpdatedAt), list.Version)
		return err
	})
	if err != nil {
		return AccessList{}, fmt.Errorf("nginxshard: create access list: %w", err)
	}
	return list, nil
}

// GetAccessList returns the access list with uid.
func (s *Store) GetAccessList(ctx context.Context, uid string) (AccessList, error) {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return AccessList{}, err
	}
	list, err := scanAccessList(s.db.SQL().QueryRowContext(ctx,
		"SELECT "+accessListColumns+" FROM access_lists WHERE uid = ?", normalized))
	if errors.Is(err, sql.ErrNoRows) {
		return AccessList{}, fmt.Errorf("%w: access list %s", ErrNotFound, normalized)
	}
	if err != nil {
		return AccessList{}, fmt.Errorf("nginxshard: get access list: %w", err)
	}
	return list, nil
}

// UpdateAccessList replaces the fields of an existing access list. The record's
// Version is the optimistic guard. The slug remains the rendered file
// identity, so changing it is allowed but breaks existing includes; callers
// keep it stable as the controller does.
func (s *Store) UpdateAccessList(ctx context.Context, list AccessList) (AccessList, error) {
	uid, err := normalizeUID(list.UID)
	if err != nil {
		return AccessList{}, err
	}
	if list.Version == 0 {
		return AccessList{}, fmt.Errorf("%w: access list update requires a positive version", ErrInvalidRecord)
	}
	if err := normalizeAccessList(&list); err != nil {
		return AccessList{}, err
	}
	list.UID = uid
	payload, err := marshalAccessListPayload(list)
	if err != nil {
		return AccessList{}, err
	}
	now := s.nowTime()
	err = s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM access_lists WHERE uid = ?", uid).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: access list %s", ErrNotFound, uid)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read access list version: %w", err)
		}
		if current != list.Version {
			return fmt.Errorf("%w: access list %s has version %d, expected %d", ErrVersionConflict, uid, current, list.Version)
		}
		if err := ensureAccessListSlugFree(ctx, tx, list.Slug, uid); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx,
			`UPDATE access_lists SET name = ?, slug = ?, fallback = ?, payload = ?, updated_at = ?, version = version + 1 WHERE uid = ? AND version = ?`,
			list.Name, list.Slug, list.Fallback, payload, formatTime(now), uid, list.Version)
		if err != nil {
			return fmt.Errorf("nginxshard: update access list: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("nginxshard: update access list: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: access list %s", ErrVersionConflict, uid)
		}
		return nil
	})
	if err != nil {
		return AccessList{}, err
	}
	return s.GetAccessList(ctx, uid)
}

// DeleteAccessList removes the access list with uid. A non-nil ifVersion is the
// optimistic guard.
func (s *Store) DeleteAccessList(ctx context.Context, uid string, ifVersion *uint64) error {
	normalized, err := normalizeUID(uid)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var current uint64
		err := tx.QueryRowContext(ctx, "SELECT version FROM access_lists WHERE uid = ?", normalized).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: access list %s", ErrNotFound, normalized)
		}
		if err != nil {
			return fmt.Errorf("nginxshard: read access list version: %w", err)
		}
		if ifVersion != nil && current != *ifVersion {
			return fmt.Errorf("%w: access list %s has version %d, expected %d", ErrVersionConflict, normalized, current, *ifVersion)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM access_lists WHERE uid = ?", normalized); err != nil {
			return fmt.Errorf("nginxshard: delete access list: %w", err)
		}
		return nil
	})
}

// ListAccessLists returns one page of access lists ordered by slug.
func (s *Store) ListAccessLists(ctx context.Context, options AccessListListOptions) (Page[AccessList], error) {
	builder, err := accessListFilter(options)
	if err != nil {
		return Page[AccessList]{}, err
	}
	if options.Cursor != "" {
		cursor, err := decodeCursor(options.Cursor)
		if err != nil {
			return Page[AccessList]{}, err
		}
		if options.Descending {
			builder.add("slug < ?", cursor)
		} else {
			builder.add("slug > ?", cursor)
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
		"SELECT "+accessListColumns+" FROM access_lists"+builder.clause()+" ORDER BY slug "+direction+" LIMIT ?", args...)
	if err != nil {
		return Page[AccessList]{}, fmt.Errorf("nginxshard: list access lists: %w", err)
	}
	defer rows.Close()
	page := Page[AccessList]{Items: make([]AccessList, 0, limit)}
	for rows.Next() {
		list, err := scanAccessList(rows)
		if err != nil {
			return Page[AccessList]{}, fmt.Errorf("nginxshard: scan access list: %w", err)
		}
		page.Items = append(page.Items, list)
	}
	if err := rows.Err(); err != nil {
		return Page[AccessList]{}, fmt.Errorf("nginxshard: list access lists: %w", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = encodeCursor(page.Items[limit-1].Slug)
	}
	return page, nil
}

// CountAccessLists returns the number of access lists matching options.
func (s *Store) CountAccessLists(ctx context.Context, options AccessListListOptions) (int64, error) {
	builder, err := accessListFilter(options)
	if err != nil {
		return 0, err
	}
	var count int64
	if err := s.db.SQL().QueryRowContext(ctx,
		"SELECT count(*) FROM access_lists"+builder.clause(), builder.args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("nginxshard: count access lists: %w", err)
	}
	return count, nil
}

// accessListFilter builds the shared access list conditions.
func accessListFilter(options AccessListListOptions) (*whereBuilder, error) {
	builder := &whereBuilder{}
	if options.UID != "" {
		uid, err := normalizeUID(options.UID)
		if err != nil {
			return nil, err
		}
		builder.add("uid = ?", uid)
	}
	if options.NameLike != "" {
		builder.add("name LIKE ?", likePattern(options.NameLike))
	}
	return builder, nil
}

// ensureAccessListUIDFree rejects a uid that a different list already uses.
func ensureAccessListUIDFree(ctx context.Context, tx *sql.Tx, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM access_lists WHERE uid = ?", uid).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check access list uid: %w", err)
	default:
		return fmt.Errorf("%w: access list uid %s", ErrDuplicate, uid)
	}
}

// ensureAccessListSlugFree rejects a slug that another list already uses.
func ensureAccessListSlugFree(ctx context.Context, tx *sql.Tx, slug, uid string) error {
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT uid FROM access_lists WHERE slug = ?", slug).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("nginxshard: check access list slug: %w", err)
	case existing != uid:
		return fmt.Errorf("%w: access list slug %q", ErrDuplicate, slug)
	default:
		return nil
	}
}
