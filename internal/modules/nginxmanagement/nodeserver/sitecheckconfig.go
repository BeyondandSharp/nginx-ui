package nodeserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Actions of the node-owned site-check configuration protocol. The records
// used to live in the controller database; the node database owns them now, so
// a relocated site checker and the navigation/health-check routes read and
// write the same rows the node module can see.
const (
	// ActionSiteCheckConfigsList returns every site config.
	ActionSiteCheckConfigsList = "sitecheck.configs_list"
	// ActionSiteCheckConfigUpsert creates or updates one site config by site
	// key (or by id when the payload carries one).
	ActionSiteCheckConfigUpsert = "sitecheck.config_upsert"
	// ActionSiteCheckConfigUpdateFields updates only the given columns of one
	// site config and returns the stored record.
	ActionSiteCheckConfigUpdateFields = "sitecheck.config_update_fields"
	// ActionSiteCheckConfigsDeleteIndexes unscoped-deletes the configs of the
	// given site indexes.
	ActionSiteCheckConfigsDeleteIndexes = "sitecheck.configs_delete_indexes"
	// ActionSiteCheckConfigsDeleteAll unscoped-deletes every site config.
	ActionSiteCheckConfigsDeleteAll = "sitecheck.configs_delete_all"
	// ActionSiteCheckConfigsByIndex returns the configs of one site index.
	ActionSiteCheckConfigsByIndex = "sitecheck.configs_by_index"
	// ActionSiteResolveIndex returns the node site row id of a site name,
	// creating the row when the controller resolved a path without one.
	ActionSiteResolveIndex = "sites.resolve_index"
)

// SiteConfigListResult is the sitecheck.configs_list and
// sitecheck.configs_by_index response. The configs carry no file content: the
// record only holds probe settings and sitelist links.
type SiteConfigListResult struct {
	OK      bool               `json:"ok"`
	Configs []model.SiteConfig `json:"configs"`
}

// SiteConfigUpsertParams is the sitecheck.config_upsert payload. The config is
// the full controller model shape, including the nested JSON probe settings.
type SiteConfigUpsertParams struct {
	Config model.SiteConfig `json:"config"`
}

// SiteConfigUpdateFieldsParams is the sitecheck.config_update_fields payload.
// Fields is a map so a caller can update one column without rewriting the
// others; only the columns listed in siteConfigSitelistFields are accepted.
type SiteConfigUpdateFieldsParams struct {
	ID     uint64         `json:"id"`
	Fields map[string]any `json:"fields"`
}

// SiteConfigResult is the sitecheck.config_upsert and
// sitecheck.config_update_fields response. It carries the stored record so the
// caller can cache the row identity the node database owns.
type SiteConfigResult struct {
	OK     bool             `json:"ok"`
	Config model.SiteConfig `json:"config"`
}

// SiteConfigDeleteResult is the sitecheck.configs_delete_indexes and
// sitecheck.configs_delete_all response. Deleted is the number of rows the
// unscoped delete removed.
type SiteConfigDeleteResult struct {
	OK      bool  `json:"ok"`
	Deleted int64 `json:"deleted"`
}

// SiteResolveIndexParams is the sites.resolve_index payload. The controller
// resolves the file path with internal/site and passes it here, because only
// the controller owns the nginx configuration directory.
type SiteResolveIndexParams struct {
	SiteName string `json:"site_name"`
	Path     string `json:"path"`
}

// SiteResolveIndexResult is the sites.resolve_index response.
type SiteResolveIndexResult struct {
	OK   bool   `json:"ok"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

// siteConfigSitelistFields are the columns the controller's sitelist
// reconciliation may patch. Health-check settings have their own node-side
// route and are never patched through sitecheck.config_update_fields.
var siteConfigSitelistFields = map[string]struct{}{
	"site_key":    {},
	"site_name":   {},
	"site_id":     {},
	"site_index":  {},
	"host":        {},
	"port":        {},
	"scheme":      {},
	"display_url": {},
}

// siteConfigUpdatePatch is the typed view of one config_update_fields patch. A
// field that the caller did not send stays nil and is not written.
type siteConfigUpdatePatch struct {
	SiteKey    *string `json:"site_key"`
	SiteName   *string `json:"site_name"`
	SiteID     *uint64 `json:"site_id"`
	SiteIndex  *uint64 `json:"site_index"`
	Host       *string `json:"host"`
	Port       *int    `json:"port"`
	Scheme     *string `json:"scheme"`
	DisplayURL *string `json:"display_url"`
}

// ListSiteConfigs returns every site config ordered by id.
func (s *Store) ListSiteConfigs(ctx context.Context) (SiteConfigListResult, error) {
	var rows []model.SiteConfig
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return SiteConfigListResult{}, fmt.Errorf("list site configs: %w", err)
	}
	return SiteConfigListResult{OK: true, Configs: rows}, nil
}

// UpsertSiteConfig stores one full site config. A record is matched by id
// first and by site key second, so a repeated seed or a save of an existing
// site keeps the row identity and creation timestamp. A new record takes the
// id the database assigns, or the incoming id when the caller supplied one
// (the controller seed preserves the controller ids).
func (s *Store) UpsertSiteConfig(ctx context.Context, params SiteConfigUpsertParams) (SiteConfigResult, error) {
	in := params.Config
	if in.ID == 0 && strings.TrimSpace(in.SiteKey) == "" {
		return SiteConfigResult{}, errors.New("sitecheck.config_upsert requires an id or a site_key")
	}

	stored, found, err := s.findSiteConfig(ctx, in)
	if err != nil {
		return SiteConfigResult{}, err
	}
	storedID := stored.ID
	if found {
		updates := in
		updates.Model = stored.Model
		if err := s.db.WithContext(ctx).Model(stored).Select(siteConfigMutableColumns).Updates(&updates).Error; err != nil {
			return SiteConfigResult{}, fmt.Errorf("update site config %d: %w", stored.ID, err)
		}
	} else {
		record := in
		record.Model = model.Model{ID: in.ID, CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt}
		if err := s.db.WithContext(ctx).Create(&record).Error; err != nil {
			return SiteConfigResult{}, fmt.Errorf("create site config: %w", err)
		}
		storedID = record.ID
	}

	reloaded, err := s.readSiteConfigByID(ctx, storedID)
	if err != nil {
		return SiteConfigResult{}, err
	}
	return SiteConfigResult{OK: true, Config: reloaded}, nil
}

// findSiteConfig resolves the record one upsert targets: by id when the
// payload carries one, then by site key.
func (s *Store) findSiteConfig(ctx context.Context, in model.SiteConfig) (model.SiteConfig, bool, error) {
	var row model.SiteConfig
	if in.ID != 0 {
		err := s.db.WithContext(ctx).Where("id = ?", in.ID).First(&row).Error
		switch {
		case err == nil:
			return row, true, nil
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return model.SiteConfig{}, false, fmt.Errorf("find site config %d: %w", in.ID, err)
		}
	}
	key := strings.TrimSpace(in.SiteKey)
	if key == "" {
		return model.SiteConfig{}, false, nil
	}
	err := s.db.WithContext(ctx).Where("site_key = ?", key).Order("id").First(&row).Error
	switch {
	case err == nil:
		return row, true, nil
	case errors.Is(err, gorm.ErrRecordNotFound):
		return model.SiteConfig{}, false, nil
	default:
		return model.SiteConfig{}, false, fmt.Errorf("find site config %q: %w", key, err)
	}
}

// readSiteConfigByID reads back the record one upsert stored, so the response
// reports the identity the database owns.
func (s *Store) readSiteConfigByID(ctx context.Context, id uint64) (model.SiteConfig, error) {
	var row model.SiteConfig
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&row).Error; err != nil {
		return model.SiteConfig{}, fmt.Errorf("read site config %d: %w", id, err)
	}
	return row, nil
}

// UpdateSiteConfigFields updates only the given columns of one site config and
// returns the stored record.
func (s *Store) UpdateSiteConfigFields(ctx context.Context, params SiteConfigUpdateFieldsParams) (SiteConfigResult, error) {
	if params.ID == 0 {
		return SiteConfigResult{}, errors.New("sitecheck.config_update_fields requires an id")
	}
	updates, err := siteConfigFieldUpdates(params.Fields)
	if err != nil {
		return SiteConfigResult{}, err
	}
	if len(updates) == 0 {
		return SiteConfigResult{}, errors.New("sitecheck.config_update_fields requires fields")
	}

	var existing model.SiteConfig
	if err := s.db.WithContext(ctx).Where("id = ?", params.ID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return SiteConfigResult{}, fmt.Errorf("site config %d not found", params.ID)
		}
		return SiteConfigResult{}, fmt.Errorf("find site config %d: %w", params.ID, err)
	}
	if err := s.db.WithContext(ctx).Model(&existing).Updates(updates).Error; err != nil {
		return SiteConfigResult{}, fmt.Errorf("update site config %d: %w", params.ID, err)
	}

	var stored model.SiteConfig
	if err := s.db.WithContext(ctx).Where("id = ?", params.ID).First(&stored).Error; err != nil {
		return SiteConfigResult{}, fmt.Errorf("read site config %d: %w", params.ID, err)
	}
	return SiteConfigResult{OK: true, Config: stored}, nil
}

// siteConfigFieldUpdates turns the generic patch into typed column values. An
// unknown column is an error: the protocol only allows the sitelist columns,
// and silently ignoring a typo would lose an update.
func siteConfigFieldUpdates(fields map[string]any) (map[string]any, error) {
	for name := range fields {
		if _, ok := siteConfigSitelistFields[name]; !ok {
			return nil, fmt.Errorf("sitecheck.config_update_fields does not support field %q", name)
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode site config fields: %w", err)
	}
	var patch siteConfigUpdatePatch
	if err := json.Unmarshal(raw, &patch); err != nil {
		return nil, fmt.Errorf("decode site config fields: %w", err)
	}
	updates := make(map[string]any, len(fields))
	if patch.SiteKey != nil {
		updates["site_key"] = *patch.SiteKey
	}
	if patch.SiteName != nil {
		updates["site_name"] = *patch.SiteName
	}
	if patch.SiteID != nil {
		updates["site_id"] = *patch.SiteID
	}
	if patch.SiteIndex != nil {
		updates["site_index"] = *patch.SiteIndex
	}
	if patch.Host != nil {
		updates["host"] = *patch.Host
	}
	if patch.Port != nil {
		updates["port"] = *patch.Port
	}
	if patch.Scheme != nil {
		updates["scheme"] = *patch.Scheme
	}
	if patch.DisplayURL != nil {
		updates["display_url"] = *patch.DisplayURL
	}
	return updates, nil
}

// DeleteSiteConfigsByIndexes unscoped-deletes every config of the given site
// indexes. It mirrors the controller-era duplicate repair on node rows.
func (s *Store) DeleteSiteConfigsByIndexes(ctx context.Context, indexes []uint64) (SiteConfigDeleteResult, error) {
	if len(indexes) == 0 {
		return SiteConfigDeleteResult{OK: true}, nil
	}
	result := s.db.WithContext(ctx).Unscoped().
		Where("site_index IN ?", indexes).
		Delete(&model.SiteConfig{})
	if result.Error != nil {
		return SiteConfigDeleteResult{}, fmt.Errorf("delete site configs by index: %w", result.Error)
	}
	return SiteConfigDeleteResult{OK: true, Deleted: result.RowsAffected}, nil
}

// DeleteAllSiteConfigs unscoped-deletes every site config.
func (s *Store) DeleteAllSiteConfigs(ctx context.Context) (SiteConfigDeleteResult, error) {
	result := s.db.WithContext(ctx).Unscoped().
		Session(&gorm.Session{AllowGlobalUpdate: true}).
		Delete(&model.SiteConfig{})
	if result.Error != nil {
		return SiteConfigDeleteResult{}, fmt.Errorf("delete all site configs: %w", result.Error)
	}
	return SiteConfigDeleteResult{OK: true, Deleted: result.RowsAffected}, nil
}

// SiteConfigsByIndex returns the configs of one site index, newest update
// first, matching the controller-era lookup order.
func (s *Store) SiteConfigsByIndex(ctx context.Context, siteIndex uint64) (SiteConfigListResult, error) {
	var rows []model.SiteConfig
	if err := s.db.WithContext(ctx).
		Where("site_index = ?", siteIndex).
		Order("updated_at desc, id desc").
		Find(&rows).Error; err != nil {
		return SiteConfigListResult{}, fmt.Errorf("list site configs of index %d: %w", siteIndex, err)
	}
	return SiteConfigListResult{OK: true, Configs: rows}, nil
}

// ResolveSiteIndex returns the site row id of the resolved path, creating the
// row when the node has none. The controller computes the path with
// internal/site because only it owns the nginx configuration directory.
func (s *Store) ResolveSiteIndex(ctx context.Context, params SiteResolveIndexParams) (SiteResolveIndexResult, error) {
	path := strings.TrimSpace(params.Path)
	if path == "" {
		return SiteResolveIndexResult{}, errors.New("sites.resolve_index requires a path")
	}
	existing, err := s.GetSiteByPath(ctx, path)
	if err == nil {
		return SiteResolveIndexResult{OK: true, ID: existing.Site.ID, Path: existing.Site.Path}, nil
	}
	if !errors.Is(err, ErrSiteNotFound) {
		return SiteResolveIndexResult{}, err
	}
	created, err := s.UpsertSite(ctx, SiteUpsertParams{Path: path})
	if err != nil {
		return SiteResolveIndexResult{}, err
	}
	return SiteResolveIndexResult{OK: true, ID: created.ID, Path: created.Path}, nil
}

// siteConfigMutableColumns are the model columns one upsert rewrites. Id and
// created_at stay with the stored row; deleted_at stays untouched so an upsert
// never resurrects a soft-deleted config by accident.
var siteConfigMutableColumns = []string{
	"SiteKey", "SiteName", "SiteID", "SiteIndex", "Host", "Port", "Scheme",
	"DisplayURL", "CustomOrder", "HealthCheckEnabled", "CheckInterval", "Timeout",
	"UserAgent", "MaxRedirects", "FollowRedirects", "CheckFavicon",
	"HealthCheckConfig", "HealthCheckAlert",
}
