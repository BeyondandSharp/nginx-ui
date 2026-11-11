package certnode

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/internal/pathutil"
)

// AutoCertSelfSigned is the auto_cert state of a generated self-signed
// certificate. It mirrors model.AutoCertSelfSigned; the node module uses the
// value instead of importing the controller model package.
const AutoCertSelfSigned = 3

// DeleteQuery selects one certificate record for certs.delete.
type DeleteQuery struct {
	// UID is the external identity and wins over the other lookup keys.
	UID string `json:"uid,omitempty"`
	// Filename is the fallback lookup key when UID is empty.
	Filename string `json:"filename,omitempty"`
	// LegacyID resolves the record by its transitional controller id when UID
	// and Filename are empty.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// IfVersion is the optional optimistic version guard.
	IfVersion *uint64 `json:"if_version,omitempty"`
	// DeleteFiles also removes the recorded certificate and private-key files.
	// It defaults to false, so a plain certs.delete keeps the old record-only
	// behavior; allowed_roots must be set for any file to be removed.
	DeleteFiles bool `json:"delete_files,omitempty"`
	// AllowedRoots lists the absolute directories a recorded file may be
	// removed from. An empty list disables file removal entirely: the record is
	// still deleted, but no path is touched.
	AllowedRoots []string `json:"allowed_roots,omitempty"`
}

// DeleteSkip records a recorded path that the delete left in place and why.
// A skip is not an error: an out-of-root path, a missing file or a failed
// removal is reported here after the record itself was deleted.
type DeleteSkip struct {
	// Path is the recorded path that was kept.
	Path string `json:"path"`
	// Reason explains why the path was not removed.
	Reason string `json:"reason"`
}

// DeleteResult is the certs.delete response. DeletedFiles is never nil.
type DeleteResult struct {
	OK           bool         `json:"ok"`
	UID          string       `json:"uid"`
	DeletedFiles []string     `json:"deleted_files"`
	DeletedDir   string       `json:"deleted_dir,omitempty"`
	Skipped      []DeleteSkip `json:"skipped,omitempty"`
}

// Delete removes one certificate record and, when asked, the files it records.
// It resolves the uid from the query and returns the normalized identity with
// the cleanup outcome.
//
// The record is deleted before any file is touched, so a missing record or a
// stale if_version leaves the filesystem untouched. File removal is opt-in and
// bounded: it only runs when DeleteFiles is set and allowed_roots is non-empty,
// and a recorded path is only removed when the containment check accepts it.
// The self-signed directory case mirrors the controller's
// cleanupSelfSignedCertFiles rule: the directory of a self-signed auto-cert is
// removed when the certificate and key share it and it is strictly below an
// allowed root. The directory is never removed when it is the allowed root
// itself, because that would delete unrelated certificates.
func (n *Node) Delete(ctx context.Context, query DeleteQuery) (DeleteResult, error) {
	uid, err := n.resolveDeleteUID(ctx, query)
	if err != nil {
		return DeleteResult{}, err
	}
	normalized, err := certshard.NormalizeUID(uid)
	if err != nil {
		return DeleteResult{}, err
	}
	// Read the record first: the cleanup needs the recorded paths and the
	// auto-cert state, and a version guard failure must not remove files.
	record, err := n.store.Get(ctx, normalized)
	if err != nil {
		return DeleteResult{}, err
	}
	if err := n.store.Delete(ctx, normalized, query.IfVersion); err != nil {
		return DeleteResult{}, err
	}
	result := DeleteResult{OK: true, UID: normalized, DeletedFiles: []string{}}
	if query.DeleteFiles {
		cleanupDeletedCertificateFiles(&result, record, query.AllowedRoots)
	}
	return result, nil
}

// resolveDeleteUID resolves the record identity of a delete request. uid wins
// over filename, and legacy_id is the last fallback.
func (n *Node) resolveDeleteUID(ctx context.Context, query DeleteQuery) (string, error) {
	uid := strings.TrimSpace(query.UID)
	if uid != "" {
		return uid, nil
	}
	if filename := strings.TrimSpace(query.Filename); filename != "" {
		return n.uidByFilename(ctx, filename)
	}
	if query.LegacyID != nil {
		if *query.LegacyID <= 0 {
			return "", fmt.Errorf("params.legacy_id must be greater than zero: %d", *query.LegacyID)
		}
		view, err := n.getByLegacyID(ctx, *query.LegacyID)
		if err != nil {
			return "", err
		}
		return view.UID, nil
	}
	return "", errors.New("params.uid, params.filename or params.legacy_id is required")
}

// cleanupDeletedCertificateFiles removes the files recorded on a deleted
// record. The roots bound every removal; a recorded path outside the roots is
// skipped with a reason instead of failing the delete.
func cleanupDeletedCertificateFiles(result *DeleteResult, record certshard.Cert, allowedRoots []string) {
	roots := normalizeAllowedRoots(allowedRoots)
	certPath := cleanRecordedPath(record.SSLCertificatePath)
	keyPath := cleanRecordedPath(record.SSLCertificateKeyPath)
	if len(roots) == 0 {
		addDeleteSkip(result, certPath, "no allowed roots are configured")
		if keyPath != certPath {
			addDeleteSkip(result, keyPath, "no allowed roots are configured")
		}
		return
	}
	if dir, ok := selfSignedCertificateDir(record, certPath, keyPath, roots); ok {
		removeSelfSignedDirectory(result, dir, certPath, keyPath)
		return
	}
	removeRecordedFile(result, certPath, roots)
	if keyPath != certPath {
		removeRecordedFile(result, keyPath, roots)
	}
}

// selfSignedCertificateDir returns the directory a self-signed auto-cert owns,
// mirroring the controller cleanup rule: the certificate and key must share one
// directory, and the directory, the certificate and the key must all be under
// the same allowed root. The directory must be strictly below the root so the
// directory itself is not removed.
func selfSignedCertificateDir(record certshard.Cert, certPath, keyPath string, roots []string) (string, bool) {
	if record.AutoCert != AutoCertSelfSigned || certPath == "" || keyPath == "" {
		return "", false
	}
	certDir := filepath.Dir(certPath)
	if certDir == "." || certDir != filepath.Dir(keyPath) {
		return "", false
	}
	dir := filepath.Clean(certDir)
	for _, root := range roots {
		if !pathStrictlyWithinRoot(dir, root) {
			continue
		}
		if pathWithinRoot(certPath, root) && pathWithinRoot(keyPath, root) {
			return dir, true
		}
	}
	return "", false
}

// removeSelfSignedDirectory removes the whole directory of a self-signed
// auto-cert. The files are reported as deleted only after the directory
// removal succeeded.
func removeSelfSignedDirectory(result *DeleteResult, dir, certPath, keyPath string) {
	contained := make([]string, 0, 2)
	for _, path := range []string{certPath, keyPath} {
		if recordedPathExists(path) {
			contained = append(contained, path)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		addDeleteSkip(result, dir, "remove the self-signed certificate directory: "+err.Error())
		return
	}
	result.DeletedDir = dir
	for _, path := range contained {
		appendDeletedFile(result, path)
	}
}

// removeRecordedFile removes one recorded file when it is under an allowed
// root. A missing file is fine; any other failure is reported as a skip.
func removeRecordedFile(result *DeleteResult, path string, roots []string) {
	if path == "" {
		return
	}
	if !pathWithinAnyRoot(path, roots) {
		addDeleteSkip(result, path, "the path is not under an allowed root")
		return
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		addDeleteSkip(result, path, "remove the file: "+err.Error())
		return
	}
	appendDeletedFile(result, path)
}

// normalizeAllowedRoots resolves the allowed roots to cleaned absolute paths,
// dropping empty and duplicate entries.
func normalizeAllowedRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	return out
}

// cleanRecordedPath resolves a path read from a certificate record to a
// cleaned absolute path. An empty value stays empty.
func cleanRecordedPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(abs)
}

// pathWithinAnyRoot reports whether path is under at least one allowed root.
func pathWithinAnyRoot(path string, roots []string) bool {
	for _, root := range roots {
		if pathWithinRoot(path, root) {
			return true
		}
	}
	return false
}

// pathWithinRoot reports whether path is the root or lives below it. The
// containment check resolves existing symlinks, so a link that points outside
// the root is rejected. It is the pathutil check helper.IsUnderDirectory wraps
// on the controller; the node module calls pathutil directly to stay free of
// the controller dependency graph.
func pathWithinRoot(path, root string) bool {
	ok, err := pathutil.IsUnderDirectoryE(path, root)
	return err == nil && ok
}

// pathStrictlyWithinRoot reports whether path lives below root and is not the
// root itself.
func pathStrictlyWithinRoot(path, root string) bool {
	if !pathWithinRoot(path, root) {
		return false
	}
	resolvedPath, err := pathutil.ResolveExistingSymlinks(path)
	if err != nil {
		return false
	}
	resolvedRoot, err := pathutil.ResolveExistingSymlinks(root)
	if err != nil {
		return false
	}
	return filepath.Clean(resolvedPath) != filepath.Clean(resolvedRoot)
}

// recordedPathExists reports whether a recorded path exists, including a
// dangling symlink.
func recordedPathExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// addDeleteSkip records a skipped path with its reason. Empty paths are
// ignored.
func addDeleteSkip(result *DeleteResult, path, reason string) {
	if path == "" {
		return
	}
	result.Skipped = append(result.Skipped, DeleteSkip{Path: path, Reason: reason})
}

// appendDeletedFile records a removed file once.
func appendDeletedFile(result *DeleteResult, path string) {
	if path == "" {
		return
	}
	for _, existing := range result.DeletedFiles {
		if existing == path {
			return
		}
	}
	result.DeletedFiles = append(result.DeletedFiles, path)
}
