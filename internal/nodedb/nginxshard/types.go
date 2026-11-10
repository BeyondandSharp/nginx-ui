package nginxshard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Store table names, as they appear in the node database and in a Verify
// report.
const (
	// TableSites is the sites table.
	TableSites = "sites"
	// TableStreams is the streams table.
	TableStreams = "streams"
	// TableAccessLists is the access_lists table.
	TableAccessLists = "access_lists"
	// TableUpstreamConfigs is the upstream_configs table.
	TableUpstreamConfigs = "upstream_configs"
)

// Access-rule and fallback values mirror the nginx-management model without
// importing it. The node shard keeps the same wire values the API already uses.
const (
	// AccessRuleAllow is an allow access rule.
	AccessRuleAllow = "allow"
	// AccessRuleDeny is a deny access rule.
	AccessRuleDeny = "deny"
	// AccessRuleRef expands the rules of another access list.
	AccessRuleRef = "ref"

	// FallbackDeny denies a request that no rule matched.
	FallbackDeny = "deny"
	// FallbackAllow allows a request that no rule matched.
	FallbackAllow = "allow"
)

// Errors returned by the store and mapped to storage contract codes by the
// provider. Callers should match them with errors.Is.
var (
	// ErrNotFound reports a uid that no record in the shard uses.
	ErrNotFound = errors.New("nginxshard: record not found")
	// ErrVersionConflict reports a stale optimistic version on update or
	// delete.
	ErrVersionConflict = errors.New("nginxshard: version conflict")
	// ErrDuplicate reports a uid, path, slug or socket already in use.
	ErrDuplicate = errors.New("nginxshard: record already exists")
	// ErrInvalidUID reports a uid that is not a canonical lower-case RFC 4122
	// version 4 or version 5 UUID.
	ErrInvalidUID = errors.New("nginxshard: invalid uid")
	// ErrInvalidRecord reports a record that violates a shard invariant.
	ErrInvalidRecord = errors.New("nginxshard: invalid record")
	// ErrInvalidCursor reports a malformed list cursor.
	ErrInvalidCursor = errors.New("nginxshard: invalid cursor")
)

// Site is one node-local site record. UID is the external identity; Path is
// the nginx configuration path and the stable ordering key. NamespaceUID is the
// external namespace key supplied by the controller; the controller's numeric
// namespace id is never stored on a node. Description and any future
// non-queried field live in the table's JSON payload. SyncNodeIDs is the
// replication policy carried with the record for import reconciliation; the
// controller remains its authority. A site's enabled state is derived from the
// nginx configuration tree (whether an enabled symlink exists), not from a node
// database column, so it is not a shard field.
type Site struct {
	UID           string    `json:"uid"`
	Path          string    `json:"path"`
	NamespaceUID  string    `json:"namespace_uid,omitempty"`
	Description   string    `json:"description,omitempty"`
	Advanced      bool      `json:"advanced"`
	RemoteEnabled bool      `json:"remote_enabled"`
	ManagedBy     string    `json:"managed_by,omitempty"`
	SyncNodeIDs   []uint64  `json:"sync_node_ids"`
	Version       uint64    `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Hash returns the deterministic content hash of the site record. It covers
// the external identity and every node-owned field but not the node-local
// version or timestamps, so equal logical records hash equally on every node.
func (s Site) Hash() (string, error) {
	return hashValue(struct {
		UID           string   `json:"uid"`
		Path          string   `json:"path"`
		NamespaceUID  string   `json:"namespace_uid"`
		Description   string   `json:"description"`
		Advanced      bool     `json:"advanced"`
		RemoteEnabled bool     `json:"remote_enabled"`
		ManagedBy     string   `json:"managed_by"`
		SyncNodeIDs   []uint64 `json:"sync_node_ids"`
	}{
		UID: s.UID, Path: s.Path, NamespaceUID: normalizeNamespaceUID(s.NamespaceUID),
		Description: s.Description, Advanced: s.Advanced,
		RemoteEnabled: s.RemoteEnabled, ManagedBy: s.ManagedBy,
		SyncNodeIDs: normalizeNodeIDs(s.SyncNodeIDs),
	})
}

// Stream is one node-local stream record. UID is the external identity; Path
// is the stable ordering key; NamespaceUID is the external namespace key. Like
// a site, a stream's enabled state is derived from the configuration tree and
// is not a shard column.
type Stream struct {
	UID           string    `json:"uid"`
	Path          string    `json:"path"`
	NamespaceUID  string    `json:"namespace_uid,omitempty"`
	Advanced      bool      `json:"advanced"`
	RemoteEnabled bool      `json:"remote_enabled"`
	SyncNodeIDs   []uint64  `json:"sync_node_ids"`
	Version       uint64    `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Hash returns the deterministic content hash of the stream record.
func (s Stream) Hash() (string, error) {
	return hashValue(struct {
		UID           string   `json:"uid"`
		Path          string   `json:"path"`
		NamespaceUID  string   `json:"namespace_uid"`
		Advanced      bool     `json:"advanced"`
		RemoteEnabled bool     `json:"remote_enabled"`
		SyncNodeIDs   []uint64 `json:"sync_node_ids"`
	}{
		UID: s.UID, Path: s.Path, NamespaceUID: normalizeNamespaceUID(s.NamespaceUID),
		Advanced: s.Advanced, RemoteEnabled: s.RemoteEnabled,
		SyncNodeIDs: normalizeNodeIDs(s.SyncNodeIDs),
	})
}

// AccessRule is one line of an access list. Type is allow, deny or ref; Value
// holds the address of an allow or deny rule; RefUID holds the uid of the
// referenced access list in this shard for a ref rule. Note is free text.
type AccessRule struct {
	Type   string `json:"type"`
	Value  string `json:"value,omitempty"`
	RefUID string `json:"ref_uid,omitempty"`
	Note   string `json:"note,omitempty"`
}

// AccessList is one node-local access list. UID is the external identity, Slug
// names the rendered file and is the stable ordering key, and Fallback decides
// the default when no rule matches. Rules live in the table's JSON payload.
type AccessList struct {
	UID       string       `json:"uid"`
	Name      string       `json:"name"`
	Slug      string       `json:"slug"`
	Fallback  string       `json:"fallback"`
	Rules     []AccessRule `json:"rules"`
	Version   uint64       `json:"version"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// Hash returns the deterministic content hash of the access list record.
func (a AccessList) Hash() (string, error) {
	rules := a.Rules
	if rules == nil {
		rules = []AccessRule{}
	}
	return hashValue(struct {
		UID      string       `json:"uid"`
		Name     string       `json:"name"`
		Slug     string       `json:"slug"`
		Fallback string       `json:"fallback"`
		Rules    []AccessRule `json:"rules"`
	}{
		UID: a.UID, Name: a.Name, Slug: a.Slug, Fallback: a.Fallback, Rules: rules,
	})
}

// UpstreamConfig is one node-local upstream configuration. UID is the external
// identity, Socket is the host:port key and the stable ordering key, and
// Enabled records whether nginx should use the upstream.
type UpstreamConfig struct {
	UID       string    `json:"uid"`
	Socket    string    `json:"socket"`
	Enabled   bool      `json:"enabled"`
	Version   uint64    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Hash returns the deterministic content hash of the upstream config record.
func (u UpstreamConfig) Hash() (string, error) {
	return hashValue(struct {
		UID     string `json:"uid"`
		Socket  string `json:"socket"`
		Enabled bool   `json:"enabled"`
	}{UID: u.UID, Socket: u.Socket, Enabled: u.Enabled})
}

// Page is one page of store records. Next is an opaque cursor for the next
// page and is empty on the last page.
type Page[T any] struct {
	Items []T
	Next  string
}

// SiteListOptions selects and pages sites. UID and PathLike are optional
// filters; NamespaceUID matches the external namespace key. Limit is
// normalized to the storage contract's default and maximum. Descending flips
// the stable path order and the cursor direction.
type SiteListOptions struct {
	UID          string
	NamespaceUID string
	PathLike     string
	Limit        int
	Cursor       string
	Descending   bool
}

// StreamListOptions selects and pages streams.
type StreamListOptions struct {
	UID          string
	NamespaceUID string
	PathLike     string
	Limit        int
	Cursor       string
	Descending   bool
}

// AccessListListOptions selects and pages access lists. NameLike matches the
// list name.
type AccessListListOptions struct {
	UID        string
	NameLike   string
	Limit      int
	Cursor     string
	Descending bool
}

// UpstreamConfigListOptions selects and pages upstream configs. Enabled is an
// optional exact filter; SocketLike matches the socket.
type UpstreamConfigListOptions struct {
	UID        string
	Enabled    *bool
	SocketLike string
	Limit      int
	Cursor     string
	Descending bool
}

// hashValue returns the hex SHA-256 of the canonical JSON encoding of value.
func hashValue(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("nginxshard: hash record: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}
