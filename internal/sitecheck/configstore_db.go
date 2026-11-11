package sitecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"gorm.io/gorm"
)

// errSiteConfigStoreUnavailable reports a DB-backed store without a bound
// controller query handle. Tests run without a controller database; the site
// config cache load treats this as the historical "skip the batch load" case so
// a pre-populated cache keeps working.
var errSiteConfigStoreUnavailable = errors.New("site config store has no controller database")

// dbSiteConfigStore is the controller-table implementation of SiteConfigStore.
// It exists for the tests that still need the controller table and for the
// legacy repair helpers, which belong to the controller-table era. Production
// uses the node-backed store.
type dbSiteConfigStore struct{}

// newDBSiteConfigStore returns a store over the controller site_configs table.
func newDBSiteConfigStore() SiteConfigStore {
	return dbSiteConfigStore{}
}

// IsNodeStore marks the store as controller-backed, so the legacy repair
// helpers stay available.
func (dbSiteConfigStore) IsNodeStore() bool {
	return false
}

// List returns every controller site config.
func (dbSiteConfigStore) List(ctx context.Context) ([]*model.SiteConfig, error) {
	sc := query.SiteConfig
	if sc == nil {
		return nil, errSiteConfigStoreUnavailable
	}
	configs, err := sc.WithContext(ctx).Find()
	if err != nil {
		return nil, fmt.Errorf("failed to load site configs: %w", err)
	}
	return configs, nil
}

// Save creates or updates one controller site config, preserving the row
// identity and creation timestamp of an existing record.
func (dbSiteConfigStore) Save(ctx context.Context, config *model.SiteConfig) (*model.SiteConfig, error) {
	if config == nil {
		return nil, errors.New("site config is required")
	}
	db := model.UseDB()
	if db == nil || query.SiteConfig == nil {
		return nil, errSiteConfigStoreUnavailable
	}
	db = db.WithContext(ctx)

	if config.ID != 0 {
		existing, err := findSiteConfigRow(db, "id = ?", config.ID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return saveExistingSiteConfig(db, existing, config)
		}
	}
	if key := strings.TrimSpace(config.SiteKey); key != "" {
		existing, err := findSiteConfigRow(db, "site_key = ?", key)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return saveExistingSiteConfig(db, existing, config)
		}
	}
	if err := db.Create(config).Error; err != nil {
		return nil, err
	}
	return config, nil
}

// findSiteConfigRow is Find without GORM's "record not found" trace: the
// site-check lookups are expected to miss for every secondary server_name
// (#2036).
func findSiteConfigRow(db *gorm.DB, where string, args ...any) (*model.SiteConfig, error) {
	var rows []*model.SiteConfig
	if err := db.Where(where, args...).Order("id").Limit(1).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

// saveExistingSiteConfig writes the mutable fields of incoming over the stored
// row, keeping the stored row identity and creation timestamp.
func saveExistingSiteConfig(db *gorm.DB, stored, incoming *model.SiteConfig) (*model.SiteConfig, error) {
	updated := *incoming
	updated.Model = stored.Model
	if err := db.Save(&updated).Error; err != nil {
		return nil, err
	}
	return &updated, nil
}

// UpdateFields updates only the given columns of one controller site config.
func (dbSiteConfigStore) UpdateFields(ctx context.Context, id uint64, fields map[string]any) (*model.SiteConfig, error) {
	db := model.UseDB()
	if db == nil || query.SiteConfig == nil {
		return nil, errSiteConfigStoreUnavailable
	}
	db = db.WithContext(ctx)
	existing, err := findSiteConfigRow(db, "id = ?", id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, gorm.ErrRecordNotFound
	}
	if err := db.Model(existing).Updates(fields).Error; err != nil {
		return nil, err
	}
	var stored model.SiteConfig
	if err := db.Where("id = ?", id).First(&stored).Error; err != nil {
		return nil, err
	}
	return &stored, nil
}

// DeleteByIndexes unscoped-deletes the controller configs of the given
// indexes.
func (dbSiteConfigStore) DeleteByIndexes(ctx context.Context, indexes []uint64) (int64, error) {
	if len(indexes) == 0 {
		return 0, nil
	}
	db := model.UseDB()
	if db == nil {
		return 0, errSiteConfigStoreUnavailable
	}
	result := db.WithContext(ctx).Unscoped().Where("site_index IN ?", indexes).Delete(&model.SiteConfig{})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

// DeleteAll unscoped-deletes every controller site config.
func (dbSiteConfigStore) DeleteAll(ctx context.Context) (int64, error) {
	db := model.UseDB()
	if db == nil {
		return 0, errSiteConfigStoreUnavailable
	}
	result := db.WithContext(ctx).Unscoped().
		Session(&gorm.Session{AllowGlobalUpdate: true}).
		Delete(&model.SiteConfig{})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

// ByIndex returns the controller configs of one site index, newest update
// first.
func (dbSiteConfigStore) ByIndex(ctx context.Context, siteIndex uint64) ([]*model.SiteConfig, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errSiteConfigStoreUnavailable
	}
	var candidates []*model.SiteConfig
	err := db.WithContext(ctx).
		Where("site_index = ?", siteIndex).
		Order("updated_at desc, id desc").
		Find(&candidates).Error
	if err != nil {
		return nil, err
	}
	return candidates, nil
}

// ResolveSiteIndex resolves and creates the controller sites row of a site
// name. Tests keep using this path; production resolves through the node
// module.
func (dbSiteConfigStore) ResolveSiteIndex(ctx context.Context, siteName string) (uint64, error) {
	return resolveSiteIndexInDB(nil, siteName)
}

// resolveSiteIndexInDB resolves (and creates when missing) the sites row for
// siteName. When db is non-nil the lookup and the insert run on that
// transaction. Callers holding an open SQLite transaction must pass it: an
// insert through another pooled connection would wait on the transaction's own
// write lock until busy_timeout, failing with "database is locked" and stalling
// every other database user in the meantime.
func resolveSiteIndexInDB(db *gorm.DB, siteName string) (uint64, error) {
	siteName = strings.TrimSpace(siteName)
	if siteName == "" {
		return 0, nil
	}
	path, err := site.ResolveAvailablePath(siteName)
	if err != nil {
		return 0, err
	}
	s := query.Site
	if db != nil {
		s = &query.Use(db).Site
	}
	if s == nil {
		return 0, errors.New("site query is not configured")
	}
	siteModel, err := s.Where(s.Path.Eq(path)).FirstOrCreate()
	if err != nil {
		return 0, err
	}
	return siteModel.ID, nil
}
