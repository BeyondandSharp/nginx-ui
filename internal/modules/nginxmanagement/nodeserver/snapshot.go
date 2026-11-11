package nodeserver

import (
	"context"
	"fmt"

	"github.com/0xJacky/Nginx-UI/model"
)

// Snapshot is the stable, content-free view of the node-owned
// nginx-management records a controller reader consumes. It never carries file
// contents: a reader that needs a file asks the node file action instead. The
// controller maps the records onto its HTTP shapes; it never reads them from a
// controller table.
type Snapshot struct {
	OK              bool                     `json:"ok"`
	Sites           []SnapshotSite           `json:"sites"`
	Streams         []SnapshotStream         `json:"streams"`
	AccessLists     []SnapshotAccessList     `json:"access_lists"`
	UpstreamConfigs []SnapshotUpstreamConfig `json:"upstream_configs"`
}

// SnapshotSite is one site record. The fields are the controller-side record
// columns a reader needs to enumerate the site, decide its namespace, apply
// the sync target filter and report the deployment intent.
type SnapshotSite struct {
	ID            uint64   `json:"id"`
	Path          string   `json:"path"`
	Description   string   `json:"description"`
	Advanced      bool     `json:"advanced"`
	NamespaceID   uint64   `json:"namespace_id"`
	SyncNodeIDs   []uint64 `json:"sync_node_ids"`
	RemoteEnabled bool     `json:"remote_enabled"`
	ManagedBy     string   `json:"managed_by"`
}

// SnapshotStream is one stream record.
type SnapshotStream struct {
	ID            uint64   `json:"id"`
	Path          string   `json:"path"`
	Advanced      bool     `json:"advanced"`
	NamespaceID   uint64   `json:"namespace_id"`
	SyncNodeIDs   []uint64 `json:"sync_node_ids"`
	RemoteEnabled bool     `json:"remote_enabled"`
}

// SnapshotAccessList is one access list record with its ordered rules.
type SnapshotAccessList struct {
	ID       uint64             `json:"id"`
	Name     string             `json:"name"`
	Slug     string             `json:"slug"`
	Fallback string             `json:"fallback"`
	Rules    []model.AccessRule `json:"rules"`
}

// SnapshotUpstreamConfig is one managed upstream availability record. The node
// schema stores the socket and its enabled flag today; name, advanced and
// namespace_id are reserved for the richer record and stay omitted while the
// model has no such columns.
type SnapshotUpstreamConfig struct {
	ID          uint64 `json:"id"`
	Socket      string `json:"socket"`
	Name        string `json:"name,omitempty"`
	Enabled     bool   `json:"enabled"`
	Advanced    bool   `json:"advanced,omitempty"`
	NamespaceID uint64 `json:"namespace_id,omitempty"`
}

// Snapshot reads the node-owned records a controller reader needs. Every
// record set is ordered by id and every list is non-nil, so two calls on the
// same database return the same JSON shape and the item order is stable.
func (s *Store) Snapshot(ctx context.Context) (Snapshot, error) {
	db := s.db.WithContext(ctx)
	snapshot := Snapshot{
		OK:              true,
		Sites:           make([]SnapshotSite, 0),
		Streams:         make([]SnapshotStream, 0),
		AccessLists:     make([]SnapshotAccessList, 0),
		UpstreamConfigs: make([]SnapshotUpstreamConfig, 0),
	}

	var sites []model.Site
	if err := db.Order("id").Find(&sites).Error; err != nil {
		return Snapshot{}, fmt.Errorf("list node sites: %w", err)
	}
	for _, site := range sites {
		snapshot.Sites = append(snapshot.Sites, SnapshotSite{
			ID:            site.ID,
			Path:          site.Path,
			Description:   site.Description,
			Advanced:      site.Advanced,
			NamespaceID:   site.NamespaceID,
			SyncNodeIDs:   nonNilUint64s(site.SyncNodeIDs),
			RemoteEnabled: site.RemoteEnabled,
			ManagedBy:     site.ManagedBy,
		})
	}

	var streams []model.Stream
	if err := db.Order("id").Find(&streams).Error; err != nil {
		return Snapshot{}, fmt.Errorf("list node streams: %w", err)
	}
	for _, stream := range streams {
		snapshot.Streams = append(snapshot.Streams, SnapshotStream{
			ID:            stream.ID,
			Path:          stream.Path,
			Advanced:      stream.Advanced,
			NamespaceID:   stream.NamespaceID,
			SyncNodeIDs:   nonNilUint64s(stream.SyncNodeIDs),
			RemoteEnabled: stream.RemoteEnabled,
		})
	}

	var accessLists []model.AccessList
	if err := db.Order("id").Find(&accessLists).Error; err != nil {
		return Snapshot{}, fmt.Errorf("list node access lists: %w", err)
	}
	for _, accessList := range accessLists {
		snapshot.AccessLists = append(snapshot.AccessLists, SnapshotAccessList{
			ID:       accessList.ID,
			Name:     accessList.Name,
			Slug:     accessList.Slug,
			Fallback: accessList.Fallback,
			Rules:    nonNilRules(accessList.Rules),
		})
	}

	var upstreamConfigs []model.UpstreamConfig
	if err := db.Order("id").Find(&upstreamConfigs).Error; err != nil {
		return Snapshot{}, fmt.Errorf("list node upstream configs: %w", err)
	}
	for _, upstream := range upstreamConfigs {
		snapshot.UpstreamConfigs = append(snapshot.UpstreamConfigs, SnapshotUpstreamConfig{
			ID:      upstream.ID,
			Socket:  upstream.Socket,
			Enabled: upstream.Enabled,
		})
	}

	return snapshot, nil
}

// nonNilUint64s keeps the JSON list shape stable for a nil column value.
func nonNilUint64s(values []uint64) []uint64 {
	if len(values) == 0 {
		return []uint64{}
	}
	return values
}

// nonNilRules keeps the JSON list shape stable for a nil rule list.
func nonNilRules(rules []model.AccessRule) []model.AccessRule {
	if len(rules) == 0 {
		return []model.AccessRule{}
	}
	return rules
}
