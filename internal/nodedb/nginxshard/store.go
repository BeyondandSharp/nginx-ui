package nginxshard

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

// Store persists and reads the nginx-management node shard. Create it with New
// after the shard migrations have been applied. All methods are safe for
// concurrent use; writes run in the node database's immediate transactions and
// are guarded by the record version.
type Store struct {
	db  *nodedb.DB
	now func() time.Time
}

// New returns a Store over db. db must be open and migrated with Migrations.
func New(db *nodedb.DB) *Store {
	return &Store{db: db, now: time.Now}
}

// nowTime returns the current store time as UTC whole seconds, so the value a
// CRUD method returns equals the value its columns store.
func (s *Store) nowTime() time.Time {
	return s.now().UTC().Truncate(time.Second)
}

// formatTime renders a time as UTC RFC 3339, the format every shard timestamp
// column uses.
func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339)
}

// parseTime parses a UTC RFC 3339 timestamp column.
func parseTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("nginxshard: parse timestamp %q: %w", value, err)
	}
	return parsed.UTC(), nil
}

// normalizeNamespaceUID canonicalizes the external namespace key. The
// controller supplies it, so it is only lower-cased and trimmed and is not
// required to be a UUID.
func normalizeNamespaceUID(namespaceUID string) string {
	return strings.ToLower(strings.TrimSpace(namespaceUID))
}

// normalizeNodeIDs copies a replication policy, using an empty slice rather
// than nil so JSON and comparisons stay stable.
func normalizeNodeIDs(ids []uint64) []uint64 {
	if len(ids) == 0 {
		return []uint64{}
	}
	return append([]uint64(nil), ids...)
}

// marshalNodeIDs encodes a replication policy for its TEXT column.
func marshalNodeIDs(ids []uint64) (string, error) {
	encoded, err := json.Marshal(normalizeNodeIDs(ids))
	if err != nil {
		return "", fmt.Errorf("nginxshard: encode sync_node_ids: %w", err)
	}
	return string(encoded), nil
}

// likePattern builds a contains pattern for a LIKE filter.
func likePattern(value string) string {
	return "%" + strings.TrimSpace(value) + "%"
}

// encodeCursor renders an opaque pagination cursor.
func encodeCursor(key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key))
}

// decodeCursor reads an opaque pagination cursor.
func decodeCursor(cursor string) (string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(decoded) == 0 {
		return "", fmt.Errorf("%w: %q", ErrInvalidCursor, cursor)
	}
	return string(decoded), nil
}

// whereBuilder accumulates parameterized conditions for a list or count query.
type whereBuilder struct {
	conditions []string
	args       []any
}

// add appends one condition and its arguments.
func (b *whereBuilder) add(condition string, args ...any) {
	b.conditions = append(b.conditions, condition)
	b.args = append(b.args, args...)
}

// clause returns the WHERE clause including the leading keyword, or an empty
// string when no condition was added.
func (b *whereBuilder) clause() string {
	if len(b.conditions) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(b.conditions, " AND ")
}
