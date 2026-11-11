package sitecheck

import (
	"context"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/sitecheckconfig"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
)

// SiteConfigStore is the persistence seam of the site-check site configs.
//
// The records belong to the node-owned nginx-management database, so the
// production implementation dispatches to the local full core's node module.
// The controller table is not read or written on the normal paths anymore; it
// was the storage of the controller-table era. Tests inject a DB-backed or
// in-memory store so the checker runs without a node module host.
type SiteConfigStore interface {
	// List returns every site config.
	List(ctx context.Context) ([]*model.SiteConfig, error)
	// Save creates or updates one full site config and returns the stored
	// record, including the row identity the store owns.
	Save(ctx context.Context, config *model.SiteConfig) (*model.SiteConfig, error)
	// UpdateFields updates only the given columns of one config and returns
	// the stored record.
	UpdateFields(ctx context.Context, id uint64, fields map[string]any) (*model.SiteConfig, error)
	// DeleteByIndexes unscoped-deletes the configs of the given site indexes
	// and returns the number of removed rows.
	DeleteByIndexes(ctx context.Context, indexes []uint64) (int64, error)
	// DeleteAll unscoped-deletes every site config and returns the number of
	// removed rows.
	DeleteAll(ctx context.Context) (int64, error)
	// ByIndex returns the configs of one site index, newest update first.
	ByIndex(ctx context.Context, siteIndex uint64) ([]*model.SiteConfig, error)
	// ResolveSiteIndex returns the site row id of a site name, creating the
	// site row when the owner has none.
	ResolveSiteIndex(ctx context.Context, siteName string) (uint64, error)
}

// nodeBackedSiteConfigStore is implemented by a store whose records are owned
// by the nginx-management-node module. The controller-table repair and
// migration helpers are skipped for such a store; see
// reconcileSiteConfigSiteIDsIfDirty.
type nodeBackedSiteConfigStore interface {
	IsNodeStore() bool
}

// siteConfigStore is the process-wide store. It is a variable so tests can
// inject a DB-backed or in-memory store and run without a node module host.
var siteConfigStore SiteConfigStore = newNodeSiteConfigStore(sitecheckconfig.Default())

// setSiteConfigStore replaces the store and returns a function that restores
// the previous one. Tests use it to keep the checker independent of the node
// module.
func setSiteConfigStore(store SiteConfigStore) func() {
	previous := siteConfigStore
	siteConfigStore = store
	return func() {
		siteConfigStore = previous
	}
}

// siteConfigStoreIsNodeBacked reports whether the active store is backed by
// the node module. The legacy controller-table repair helpers only run when it
// is not, because the node database never held the historical dirty records.
func siteConfigStoreIsNodeBacked() bool {
	if siteConfigStore == nil {
		return false
	}
	store, ok := siteConfigStore.(nodeBackedSiteConfigStore)
	return ok && store.IsNodeStore()
}

// nodeSiteConfigStore persists the site configs through the node module.
type nodeSiteConfigStore struct {
	client *sitecheckconfig.Client
}

// newNodeSiteConfigStore returns a store backed by the given node client.
func newNodeSiteConfigStore(client *sitecheckconfig.Client) SiteConfigStore {
	return &nodeSiteConfigStore{client: client}
}

// IsNodeStore marks the store as node-backed for the legacy repair skip.
func (s *nodeSiteConfigStore) IsNodeStore() bool {
	return true
}

// List returns every node-owned site config.
func (s *nodeSiteConfigStore) List(ctx context.Context) ([]*model.SiteConfig, error) {
	return s.client.List(ctx)
}

// Save stores one full site config in the node database.
func (s *nodeSiteConfigStore) Save(ctx context.Context, config *model.SiteConfig) (*model.SiteConfig, error) {
	return s.client.Save(ctx, config)
}

// UpdateFields patches only the given columns of one node-owned config.
func (s *nodeSiteConfigStore) UpdateFields(ctx context.Context, id uint64, fields map[string]any) (*model.SiteConfig, error) {
	return s.client.UpdateFields(ctx, id, fields)
}

// DeleteByIndexes unscoped-deletes the node configs of the given indexes.
func (s *nodeSiteConfigStore) DeleteByIndexes(ctx context.Context, indexes []uint64) (int64, error) {
	return s.client.DeleteByIndexes(ctx, indexes)
}

// DeleteAll unscoped-deletes every node-owned config.
func (s *nodeSiteConfigStore) DeleteAll(ctx context.Context) (int64, error) {
	return s.client.DeleteAll(ctx)
}

// ByIndex returns the node configs of one site index.
func (s *nodeSiteConfigStore) ByIndex(ctx context.Context, siteIndex uint64) ([]*model.SiteConfig, error) {
	return s.client.ByIndex(ctx, siteIndex)
}

// ResolveSiteIndex resolves the path on the controller and asks the node
// module for the site row id, creating the row when the node has none. The
// controller owns the nginx configuration directory, so only it can turn a
// site name into the availability path the site row stores.
func (s *nodeSiteConfigStore) ResolveSiteIndex(ctx context.Context, siteName string) (uint64, error) {
	name := strings.TrimSpace(siteName)
	if name == "" {
		return 0, nil
	}
	path, err := site.ResolveAvailablePath(name)
	if err != nil {
		return 0, err
	}
	return s.client.ResolveSiteIndex(ctx, name, path)
}
