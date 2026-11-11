package nodeserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Actions of the node-owned site import protocol. The controller no longer
// writes imported files or rows itself: sites.import writes the file into the
// node nginx configuration tree, creates the enabled symlink and upserts the
// node-owned site row, so the node stays the owner of both.
const (
	// ActionSiteImport writes one site file and its node-owned row.
	ActionSiteImport = "sites.import"
	// ActionSiteInventory lists the node-owned site files for the explicit
	// import flow.
	ActionSiteInventory = "sites.inventory"
)

// Stable error codes of a failed sites.import. A controller client maps them
// onto its own sentinel errors instead of parsing messages. Keep the strings in
// sync with internal/modules/nginxmanagement/siteimport.
const (
	// CodeSiteInvalidName reports an unsafe site name.
	CodeSiteInvalidName = "invalid_site_name"
	// CodeSiteInvalidContent reports an empty file payload.
	CodeSiteInvalidContent = "invalid_site_content"
	// CodeSiteImportConflict reports a different file already at the path.
	CodeSiteImportConflict = "site_import_conflict"
	// CodeSiteManagedByIngress reports a site row owned by an ingress.
	CodeSiteManagedByIngress = "site_managed_by_ingress"
)

// Errors returned by Store.ImportSite.
var (
	// ErrSiteInvalidName reports a site name that could escape the
	// sites-available directory.
	ErrSiteInvalidName = errors.New("invalid site name")
	// ErrSiteInvalidContent reports an empty file payload.
	ErrSiteInvalidContent = errors.New("site content is empty")
	// ErrSiteImportConflict reports a different file already at the path.
	ErrSiteImportConflict = errors.New("a different site file already exists at the import path")
	// ErrSiteManagedByIngress reports a site row an ingress owns. Such rows are
	// rewritten by the ingress controller, so an import must not take them over.
	ErrSiteManagedByIngress = errors.New("site is managed by an ingress and cannot be imported")
)

// SiteImportParams is the sites.import payload.
type SiteImportParams struct {
	Name        string `json:"name"`
	Content     string `json:"content"`
	Enabled     bool   `json:"enabled"`
	NamespaceID uint64 `json:"namespace_id"`
	Description string `json:"description"`
	// SyncNodeID is the runtime node the file was imported from. When set it is
	// added to the row's sync ids, so a later save keeps pushing the site back
	// to that node.
	SyncNodeID uint64 `json:"sync_node_id"`
}

// SiteImportRow is the site record a controller importer needs back.
type SiteImportRow struct {
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
	Description string `json:"description"`
	ManagedBy   string `json:"managed_by"`
}

// SiteImportResult is the sites.import response.
type SiteImportResult struct {
	OK   bool          `json:"ok"`
	Site SiteImportRow `json:"site"`
}

// SiteInventoryEntry is one node-owned site file.
type SiteInventoryEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
	Kind    string `json:"kind"`
}

// SiteInventoryResult is the sites.inventory response.
type SiteInventoryResult struct {
	OK      bool                 `json:"ok"`
	Entries []SiteInventoryEntry `json:"entries"`
}

// SiteImportErrorCode returns the stable code of a failed sites.import, or ""
// when the error is not one of the documented refusals.
func SiteImportErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSiteInvalidName):
		return CodeSiteInvalidName
	case errors.Is(err, ErrSiteInvalidContent):
		return CodeSiteInvalidContent
	case errors.Is(err, ErrSiteImportConflict):
		return CodeSiteImportConflict
	case errors.Is(err, ErrSiteManagedByIngress):
		return CodeSiteManagedByIngress
	default:
		return ""
	}
}

// ImportSite writes one site file into the node nginx configuration tree,
// creates the enabled symlink when asked and upserts the node-owned site row.
// It refuses an unsafe name, an empty payload, a row an ingress owns and a
// different file already at the path, so an import never silently overwrites a
// configuration the operator did not select.
//
// The nginx tree is derived from the exported environment on every call: a
// worker may serve a file action before its first HTTP request, which is the
// only other place the node bootstrap maps the environment onto the settings.
func (s *Store) ImportSite(ctx context.Context, params SiteImportParams) (SiteImportResult, error) {
	name := strings.TrimSpace(params.Name)
	if invalidSiteFileName(name) {
		return SiteImportResult{}, fmt.Errorf("%w: %q", ErrSiteInvalidName, params.Name)
	}
	if strings.TrimSpace(params.Content) == "" {
		return SiteImportResult{}, ErrSiteInvalidContent
	}
	if err := loadSettings(s.getenv); err != nil {
		return SiteImportResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}
	availablePath, err := site.ResolveAvailablePath(name)
	if err != nil {
		return SiteImportResult{}, fmt.Errorf("resolve sites-available path for %q: %w", name, err)
	}

	// A row owned by an ingress is rewritten by the ingress controller, so an
	// import must not take it over.
	var row model.Site
	err = s.db.WithContext(ctx).Where("path = ?", availablePath).First(&row).Error
	if err == nil && row.ManagedBy != "" {
		return SiteImportResult{}, fmt.Errorf("%w: %s", ErrSiteManagedByIngress, availablePath)
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return SiteImportResult{}, fmt.Errorf("read site %s: %w", availablePath, err)
	}

	// An identical file is fine to import again; a different one is a conflict
	// the operator has to resolve.
	if existing, readErr := nginx.ReadFile(availablePath); readErr == nil && string(existing) != params.Content {
		return SiteImportResult{}, fmt.Errorf("%w: %s", ErrSiteImportConflict, availablePath)
	}
	if err := nginx.WriteFile(availablePath, []byte(params.Content), 0o644); err != nil {
		return SiteImportResult{}, fmt.Errorf("write site file %s: %w", availablePath, err)
	}
	if params.Enabled {
		enabledPath, err := site.ResolveEnabledPath(name)
		if err != nil {
			return SiteImportResult{}, fmt.Errorf("resolve sites-enabled path for %q: %w", name, err)
		}
		if _, statErr := nginx.Lstat(enabledPath); os.IsNotExist(statErr) {
			if err := nginx.Symlink(availablePath, enabledPath); err != nil {
				return SiteImportResult{}, fmt.Errorf("enable site %s: %w", name, err)
			}
		}
	}

	// Reuse the site-row upsert clause: it restores a soft-deleted row and
	// takes an unowned row over instead of racing the site checker's insert.
	upserted, err := s.UpsertSite(ctx, SiteUpsertParams{
		Path:        availablePath,
		NamespaceID: params.NamespaceID,
	})
	if err != nil {
		return SiteImportResult{}, err
	}
	var stored model.Site
	if err := s.db.WithContext(ctx).Where("path = ?", upserted.Path).First(&stored).Error; err != nil {
		return SiteImportResult{}, fmt.Errorf("read imported site %s: %w", availablePath, err)
	}
	stored.Description = strings.TrimSpace(params.Description)
	if params.SyncNodeID != 0 {
		stored.SyncNodeIDs = appendNodeID(stored.SyncNodeIDs, params.SyncNodeID)
	}
	if err := s.db.WithContext(ctx).Save(&stored).Error; err != nil {
		return SiteImportResult{}, fmt.Errorf("save imported site %s: %w", availablePath, err)
	}
	return SiteImportResult{OK: true, Site: SiteImportRow{
		ID:          stored.ID,
		Path:        stored.Path,
		NamespaceID: stored.NamespaceID,
		Description: stored.Description,
		ManagedBy:   stored.ManagedBy,
	}}, nil
}

// SiteInventory lists the node-owned site files: every non-directory entry of
// sites-available with the matching sites-enabled entry as its enabled state.
// A missing directory is an empty inventory, not an error, so a fresh node can
// answer the read before its nginx tree exists.
func (s *Store) SiteInventory(ctx context.Context) (SiteInventoryResult, error) {
	if err := loadSettings(s.getenv); err != nil {
		return SiteInventoryResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}
	availableDir := nginx.GetConfPath("sites-available")
	enabledDir := nginx.GetConfPath("sites-enabled")
	files, err := nginx.ReadDir(availableDir)
	if err != nil {
		if os.IsNotExist(err) {
			return SiteInventoryResult{OK: true, Entries: []SiteInventoryEntry{}}, nil
		}
		return SiteInventoryResult{}, fmt.Errorf("list %s: %w", availableDir, err)
	}
	entries := make([]SiteInventoryEntry, 0, len(files))
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		name := file.Name()
		enabled := false
		if _, statErr := nginx.Lstat(filepath.Join(enabledDir, name)); statErr == nil {
			enabled = true
		}
		entries = append(entries, SiteInventoryEntry{
			Name:    name,
			Path:    filepath.Join(availableDir, name),
			Enabled: enabled,
			Kind:    "site",
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return SiteInventoryResult{OK: true, Entries: entries}, nil
}

// invalidSiteFileName rejects names that could escape the sites-available
// directory once joined into a path. It mirrors the site handlers.
func invalidSiteFileName(name string) bool {
	return name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`)
}

// appendNodeID returns ids with nodeID appended once. A repeated import keeps
// the sync intent idempotent.
func appendNodeID(ids []uint64, nodeID uint64) []uint64 {
	for _, id := range ids {
		if id == nodeID {
			return ids
		}
	}
	return append(ids, nodeID)
}
