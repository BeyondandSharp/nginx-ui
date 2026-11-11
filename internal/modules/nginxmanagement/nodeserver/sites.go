package nodeserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Actions of the node-owned site-row protocol. They move the site rows an
// ingress apply used to write on the controller into the node database, which
// owns the rows, while keeping the controller clause logic: upsert by path
// with a soft-delete restore, delete only when the path and managed_by match,
// and a read that reports a missing row as not found.
const (
	// ActionSiteUpsert creates or takes over the site row of a path.
	ActionSiteUpsert = "sites.upsert"
	// ActionSiteDeleteByPath unscoped-deletes the row of a path when its
	// managed_by is the expected one.
	ActionSiteDeleteByPath = "sites.delete_by_path"
	// ActionSiteGetByPath returns the row of a path, or a not-found error.
	ActionSiteGetByPath = "sites.get_by_path"
)

// ErrSiteNotFound reports a sites.get_by_path for a path the node has no row
// for. Empty rows and soft-deleted rows both count as missing.
var ErrSiteNotFound = errors.New("site not found")

// CodeSiteNotFound is the stable error code of a not-found sites.get_by_path
// result, so a controller client can tell a missing row from a module failure.
const CodeSiteNotFound = "site_not_found"

// SiteUpsertParams is the sites.upsert payload.
type SiteUpsertParams struct {
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
	ManagedBy   string `json:"managed_by"`
}

// SiteRow is the site record a controller reader needs: no file content and no
// sync intent, which stay controller-side.
type SiteRow struct {
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
	ManagedBy   string `json:"managed_by"`
}

// SiteUpsertResult is the sites.upsert response.
type SiteUpsertResult struct {
	OK   bool   `json:"ok"`
	ID   uint64 `json:"id"`
	Path string `json:"path"`
}

// SiteDeleteResult is the sites.delete_by_path response. Deleted is the number
// of rows the unscoped delete removed: zero when the path is unknown or its
// managed_by is another owner's.
type SiteDeleteResult struct {
	OK      bool  `json:"ok"`
	Deleted int64 `json:"deleted"`
}

// SiteGetResult is the sites.get_by_path response.
type SiteGetResult struct {
	OK   bool    `json:"ok"`
	Site SiteRow `json:"site"`
}

// UpsertSite creates the row of path or takes an existing row over in one
// statement. The clause mirrors the controller upsert: a soft-deleted row is
// restored and the namespace and owner are reassigned. A lookup followed by an
// insert would race the site checker, which creates rows without managed_by as
// soon as the file watcher reports a new file.
func (s *Store) UpsertSite(ctx context.Context, params SiteUpsertParams) (SiteUpsertResult, error) {
	if strings.TrimSpace(params.Path) == "" {
		return SiteUpsertResult{}, errors.New("sites.upsert requires a path")
	}
	row := model.Site{
		Path:        params.Path,
		NamespaceID: params.NamespaceID,
		ManagedBy:   params.ManagedBy,
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "path"}},
		DoUpdates: clause.Assignments(map[string]any{
			"deleted_at":   nil,
			"namespace_id": params.NamespaceID,
			"managed_by":   params.ManagedBy,
		}),
	}).Create(&row).Error
	if err != nil {
		return SiteUpsertResult{}, fmt.Errorf("upsert site %s: %w", params.Path, err)
	}
	// A conflicting upsert may leave the attempted insert id on the struct, so
	// read the stored row back and report the id the database actually owns.
	var stored model.Site
	if err := s.db.WithContext(ctx).Where("path = ?", params.Path).First(&stored).Error; err != nil {
		return SiteUpsertResult{}, fmt.Errorf("read upserted site %s: %w", params.Path, err)
	}
	return SiteUpsertResult{OK: true, ID: stored.ID, Path: stored.Path}, nil
}

// DeleteSiteByPath deletes the row of path only when managed_by matches, as an
// unscoped delete so a soft-deleted row of the same owner is removed too. A
// row of another owner is left alone and reported as zero deleted.
func (s *Store) DeleteSiteByPath(ctx context.Context, path, managedBy string) (SiteDeleteResult, error) {
	if strings.TrimSpace(path) == "" {
		return SiteDeleteResult{}, errors.New("sites.delete_by_path requires a path")
	}
	result := s.db.WithContext(ctx).Unscoped().
		Where("path = ? AND managed_by = ?", path, managedBy).
		Delete(&model.Site{})
	if result.Error != nil {
		return SiteDeleteResult{}, fmt.Errorf("delete site %s: %w", path, result.Error)
	}
	return SiteDeleteResult{OK: true, Deleted: result.RowsAffected}, nil
}

// GetSiteByPath returns the row of path. A soft-deleted row is not visible
// (the controller read was scoped too), so it reports ErrSiteNotFound.
func (s *Store) GetSiteByPath(ctx context.Context, path string) (SiteGetResult, error) {
	if strings.TrimSpace(path) == "" {
		return SiteGetResult{}, errors.New("sites.get_by_path requires a path")
	}
	var row model.Site
	if err := s.db.WithContext(ctx).Where("path = ?", path).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return SiteGetResult{}, fmt.Errorf("%w: %s", ErrSiteNotFound, path)
		}
		return SiteGetResult{}, fmt.Errorf("read site %s: %w", path, err)
	}
	return SiteGetResult{OK: true, Site: SiteRow{
		ID:          row.ID,
		Path:        row.Path,
		NamespaceID: row.NamespaceID,
		ManagedBy:   row.ManagedBy,
	}}, nil
}
