package nodeserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	internalaccess "github.com/0xJacky/Nginx-UI/internal/access_list"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	internalsnippet "github.com/0xJacky/Nginx-UI/internal/snippet"
	"github.com/0xJacky/Nginx-UI/internal/stream"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Actions of the node-owned resource import protocol. The controller no longer
// writes an imported snippet, stream or access list itself: the local node
// module owns every destination file and row, so this protocol carries the
// former controller writes over the module boundary. It mirrors sites.import.
const (
	// ActionSnippetImport writes one snippet file. A snippet is file-only.
	ActionSnippetImport = "snippets.import"
	// ActionStreamImport writes one stream file and its node-owned row.
	ActionStreamImport = "streams.import"
	// ActionAccessListImport writes one access-list file and its node-owned
	// row.
	ActionAccessListImport = "access_lists.import"
)

// Stable error codes of a failed resource import. A controller client maps them
// onto its own sentinel errors instead of parsing messages. Keep the strings in
// sync with internal/modules/nginxmanagement/siteimport.
const (
	// CodeSnippetInvalidName reports an unsafe snippet file name.
	CodeSnippetInvalidName = "invalid_snippet_name"
	// CodeSnippetInvalidContent reports an empty snippet payload.
	CodeSnippetInvalidContent = "invalid_snippet_content"
	// CodeSnippetImportConflict reports a different snippet file already at
	// the path.
	CodeSnippetImportConflict = "snippet_import_conflict"
	// CodeStreamInvalidName reports an unsafe stream file name.
	CodeStreamInvalidName = "invalid_stream_name"
	// CodeStreamInvalidContent reports an empty stream payload.
	CodeStreamInvalidContent = "invalid_stream_content"
	// CodeStreamImportConflict reports a different stream file already at the
	// path.
	CodeStreamImportConflict = "stream_import_conflict"
	// CodeAccessListInvalidSlug reports a slug that cannot name an access-list
	// file.
	CodeAccessListInvalidSlug = "invalid_access_list_slug"
	// CodeAccessListInvalidContent reports an empty access-list payload.
	CodeAccessListInvalidContent = "invalid_access_list_content"
	// CodeAccessListImportConflict reports a different access-list file or a
	// row with differing content at the slug.
	CodeAccessListImportConflict = "access_list_import_conflict"
)

// Errors returned by the resource import store methods.
var (
	// ErrSnippetInvalidName reports a snippet name that could escape the
	// snippets directory.
	ErrSnippetInvalidName = errors.New("invalid snippet name")
	// ErrSnippetInvalidContent reports an empty snippet payload.
	ErrSnippetInvalidContent = errors.New("snippet content is empty")
	// ErrSnippetImportConflict reports a different file already at the snippet
	// path.
	ErrSnippetImportConflict = errors.New("a different snippet file already exists at the import path")
	// ErrStreamInvalidName reports a stream name that could escape the
	// streams-available directory.
	ErrStreamInvalidName = errors.New("invalid stream name")
	// ErrStreamInvalidContent reports an empty stream payload.
	ErrStreamInvalidContent = errors.New("stream content is empty")
	// ErrStreamImportConflict reports a different file already at the stream
	// path.
	ErrStreamImportConflict = errors.New("a different stream file already exists at the import path")
	// ErrAccessListInvalidSlug reports a slug that cannot name an access-list
	// file.
	ErrAccessListInvalidSlug = errors.New("invalid access list slug")
	// ErrAccessListInvalidContent reports an empty access-list payload.
	ErrAccessListInvalidContent = errors.New("access list content is empty")
	// ErrAccessListImportConflict reports a different access-list file or a
	// stored row whose content differs from the import.
	ErrAccessListImportConflict = errors.New("a different access list file or row already exists at the import path")
)

// SnippetImportParams is the snippets.import payload.
type SnippetImportParams struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// SnippetImportResult is the snippets.import response.
type SnippetImportResult struct {
	OK   bool   `json:"ok"`
	Name string `json:"name"`
}

// StreamImportParams is the streams.import payload.
type StreamImportParams struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	// Enabled recreates the streams-enabled symlink when the imported stream is
	// enabled on the source node.
	Enabled     bool   `json:"enabled"`
	NamespaceID uint64 `json:"namespace_id"`
	// SyncNodeID is the runtime node the file was imported from. When set it is
	// added to the row's sync ids, so a later save keeps pushing the stream
	// back to that node.
	SyncNodeID uint64 `json:"sync_node_id"`
}

// StreamImportRow is the stream record a controller importer needs back.
type StreamImportRow struct {
	ID          uint64 `json:"id"`
	Path        string `json:"path"`
	NamespaceID uint64 `json:"namespace_id"`
}

// StreamImportResult is the streams.import response.
type StreamImportResult struct {
	OK     bool            `json:"ok"`
	Stream StreamImportRow `json:"stream"`
}

// AccessListImportParams is the access_lists.import payload. The controller
// parses the rendered file into the normalized name, fallback and rules; the
// node writes the original content and stores that normalized row.
type AccessListImportParams struct {
	Slug     string             `json:"slug"`
	Content  string             `json:"content"`
	Name     string             `json:"name"`
	Fallback string             `json:"fallback"`
	Rules    []model.AccessRule `json:"rules"`
}

// AccessListImportRow is the access-list record a controller importer needs
// back.
type AccessListImportRow struct {
	ID       uint64             `json:"id"`
	Name     string             `json:"name"`
	Slug     string             `json:"slug"`
	Fallback string             `json:"fallback"`
	Rules    []model.AccessRule `json:"rules"`
}

// AccessListImportResult is the access_lists.import response.
type AccessListImportResult struct {
	OK         bool                `json:"ok"`
	AccessList AccessListImportRow `json:"access_list"`
}

// SnippetImportErrorCode returns the stable code of a failed snippets.import,
// or "" when the error is not one of the documented refusals.
func SnippetImportErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSnippetInvalidName):
		return CodeSnippetInvalidName
	case errors.Is(err, ErrSnippetInvalidContent):
		return CodeSnippetInvalidContent
	case errors.Is(err, ErrSnippetImportConflict):
		return CodeSnippetImportConflict
	default:
		return ""
	}
}

// StreamImportErrorCode returns the stable code of a failed streams.import, or
// "" when the error is not one of the documented refusals.
func StreamImportErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrStreamInvalidName):
		return CodeStreamInvalidName
	case errors.Is(err, ErrStreamInvalidContent):
		return CodeStreamInvalidContent
	case errors.Is(err, ErrStreamImportConflict):
		return CodeStreamImportConflict
	default:
		return ""
	}
}

// AccessListImportErrorCode returns the stable code of a failed
// access_lists.import, or "" when the error is not one of the documented
// refusals.
func AccessListImportErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrAccessListInvalidSlug):
		return CodeAccessListInvalidSlug
	case errors.Is(err, ErrAccessListInvalidContent):
		return CodeAccessListInvalidContent
	case errors.Is(err, ErrAccessListImportConflict):
		return CodeAccessListImportConflict
	default:
		return ""
	}
}

// ImportSnippet writes one snippet file into the node snippets directory. It
// refuses an unsafe name, an empty payload and a different file already at the
// path, so an import never silently overwrites a snippet the operator did not
// select; an identical file is imported again without a conflict.
func (s *Store) ImportSnippet(ctx context.Context, params SnippetImportParams) (SnippetImportResult, error) {
	name := strings.TrimSpace(params.Name)
	if invalidImportFileName(name) {
		return SnippetImportResult{}, fmt.Errorf("%w: %q", ErrSnippetInvalidName, params.Name)
	}
	if strings.TrimSpace(params.Content) == "" {
		return SnippetImportResult{}, ErrSnippetInvalidContent
	}
	if err := loadSettings(s.getenv); err != nil {
		return SnippetImportResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}
	dir := internalsnippet.Dir()
	if err := nginx.MkdirAll(dir, 0o755); err != nil {
		return SnippetImportResult{}, fmt.Errorf("create snippets directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, name)
	if existing, readErr := nginx.ReadFile(path); readErr == nil && string(existing) != params.Content {
		return SnippetImportResult{}, fmt.Errorf("%w: %s", ErrSnippetImportConflict, path)
	}
	if err := nginx.WriteFile(path, []byte(params.Content), 0o644); err != nil {
		return SnippetImportResult{}, fmt.Errorf("write snippet file %s: %w", path, err)
	}
	return SnippetImportResult{OK: true, Name: name}, nil
}

// ImportStream writes one stream file into the node streams-available
// directory, recreates the enabled symlink when asked and upserts the
// node-owned stream row. It refuses an unsafe name, an empty payload and a
// different file already at the path; an existing row is taken over so a
// re-import keeps its identity.
func (s *Store) ImportStream(ctx context.Context, params StreamImportParams) (StreamImportResult, error) {
	name := strings.TrimSpace(params.Name)
	if invalidImportFileName(name) {
		return StreamImportResult{}, fmt.Errorf("%w: %q", ErrStreamInvalidName, params.Name)
	}
	if strings.TrimSpace(params.Content) == "" {
		return StreamImportResult{}, ErrStreamInvalidContent
	}
	if err := loadSettings(s.getenv); err != nil {
		return StreamImportResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}
	availablePath, err := stream.ResolveAvailablePath(name)
	if err != nil {
		return StreamImportResult{}, fmt.Errorf("resolve streams-available path for %q: %w", name, err)
	}

	// An identical file is fine to import again; a different one is a conflict
	// the operator has to resolve.
	if existing, readErr := nginx.ReadFile(availablePath); readErr == nil && string(existing) != params.Content {
		return StreamImportResult{}, fmt.Errorf("%w: %s", ErrStreamImportConflict, availablePath)
	}
	if err := nginx.WriteFile(availablePath, []byte(params.Content), 0o644); err != nil {
		return StreamImportResult{}, fmt.Errorf("write stream file %s: %w", availablePath, err)
	}
	if params.Enabled {
		enabledPath, err := stream.ResolveEnabledPath(name)
		if err != nil {
			return StreamImportResult{}, fmt.Errorf("resolve streams-enabled path for %q: %w", name, err)
		}
		if _, statErr := nginx.Lstat(enabledPath); os.IsNotExist(statErr) {
			if err := nginx.Symlink(availablePath, enabledPath); err != nil {
				return StreamImportResult{}, fmt.Errorf("enable stream %s: %w", name, err)
			}
		}
	}

	var record model.Stream
	err = s.db.WithContext(ctx).Where("path = ?", availablePath).First(&record).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		record = model.Stream{Path: availablePath, NamespaceID: params.NamespaceID}
		if params.SyncNodeID != 0 {
			record.SyncNodeIDs = appendNodeID(record.SyncNodeIDs, params.SyncNodeID)
		}
		if err := s.db.WithContext(ctx).Create(&record).Error; err != nil {
			return StreamImportResult{}, fmt.Errorf("create imported stream %s: %w", availablePath, err)
		}
	case err != nil:
		return StreamImportResult{}, fmt.Errorf("read stream %s: %w", availablePath, err)
	default:
		record.NamespaceID = params.NamespaceID
		if params.SyncNodeID != 0 {
			record.SyncNodeIDs = appendNodeID(record.SyncNodeIDs, params.SyncNodeID)
		}
		if err := s.db.WithContext(ctx).Save(&record).Error; err != nil {
			return StreamImportResult{}, fmt.Errorf("save imported stream %s: %w", availablePath, err)
		}
	}
	return StreamImportResult{OK: true, Stream: StreamImportRow{
		ID:          record.ID,
		Path:        record.Path,
		NamespaceID: record.NamespaceID,
	}}, nil
}

// ImportAccessList writes one rendered access-list file into the node
// access-list directory and upserts its row by slug. The controller parsed the
// file and supplies the normalized name, fallback and rules; the node stores
// those values and the original content. A stored row or file with different
// content is a conflict, so a repeated identical import stays successful.
func (s *Store) ImportAccessList(ctx context.Context, params AccessListImportParams) (AccessListImportResult, error) {
	slug := strings.TrimSpace(params.Slug)
	if !internalaccess.ValidSlug(slug) {
		return AccessListImportResult{}, fmt.Errorf("%w: %q", ErrAccessListInvalidSlug, params.Slug)
	}
	if strings.TrimSpace(params.Content) == "" {
		return AccessListImportResult{}, ErrAccessListInvalidContent
	}
	name := strings.TrimSpace(params.Name)
	if name == "" {
		name = slug
	}
	fallback := params.Fallback
	if fallback == "" {
		fallback = model.AccessFallbackDeny
	}
	rules := cloneRules(params.Rules)

	if err := loadSettings(s.getenv); err != nil {
		return AccessListImportResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}

	// A stored row with other content is a conflict the operator has to
	// resolve; an identical row is the same list imported again.
	var existing model.AccessList
	err := s.db.WithContext(ctx).Where("slug = ?", slug).First(&existing).Error
	switch {
	case err == nil:
		if !sameImportedAccessList(existing, name, fallback, rules) {
			return AccessListImportResult{}, fmt.Errorf("%w: %s", ErrAccessListImportConflict, slug)
		}
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return AccessListImportResult{}, fmt.Errorf("read access list %s: %w", slug, err)
	}

	path := internalaccess.FilePath(slug)
	if err := nginx.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return AccessListImportResult{}, fmt.Errorf("create access list directory: %w", err)
	}
	if current, readErr := nginx.ReadFile(path); readErr == nil && string(current) != params.Content {
		return AccessListImportResult{}, fmt.Errorf("%w: %s", ErrAccessListImportConflict, path)
	}
	if err := nginx.WriteFile(path, []byte(params.Content), 0o644); err != nil {
		return AccessListImportResult{}, fmt.Errorf("write access list file %s: %w", path, err)
	}

	if errors.Is(err, gorm.ErrRecordNotFound) {
		existing = model.AccessList{Name: name, Slug: slug, Fallback: fallback, Rules: rules}
		if err := s.db.WithContext(ctx).Create(&existing).Error; err != nil {
			return AccessListImportResult{}, fmt.Errorf("create access list %s: %w", slug, err)
		}
	}
	return AccessListImportResult{OK: true, AccessList: AccessListImportRow{
		ID:       existing.ID,
		Name:     existing.Name,
		Slug:     existing.Slug,
		Fallback: existing.Fallback,
		Rules:    existing.Rules,
	}}, nil
}

// invalidImportFileName rejects import names that could escape the destination
// directory once joined into a path. It mirrors the site import check.
func invalidImportFileName(name string) bool {
	return name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`)
}

// sameImportedAccessList compares the node-owned fields of a stored list with
// the normalized values the controller parsed from the imported file.
func sameImportedAccessList(existing model.AccessList, name, fallback string, rules []model.AccessRule) bool {
	if existing.Name != name || existing.Fallback != fallback || len(existing.Rules) != len(rules) {
		return false
	}
	for index := range existing.Rules {
		if existing.Rules[index] != rules[index] {
			return false
		}
	}
	return true
}
