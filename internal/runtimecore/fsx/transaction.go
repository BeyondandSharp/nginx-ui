package fsx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	changeWrite   = "write"
	changeMkdir   = "mkdir"
	changeDelete  = "delete"
	changeSymlink = "symlink"
)

const (
	defaultFileMode = 0o644
	defaultDirMode  = 0o755
)

// Change describes one successful path-level mutation performed by a
// Transaction. Type is one of "write", "mkdir", "delete", or "symlink". Size
// and SHA256 describe the resulting content of a written regular file and are
// zero for the other types.
//
// A rename is reported as a deletion of the source path and a write, mkdir, or
// symlink of the destination path, so every entry maps to exactly one path.
type Change struct {
	Type   string
	Path   string
	Size   int64
	SHA256 string
}

// snapshot records the state of one path before the transaction first mutates
// it. A snapshot of a missing path restores by removing whatever the
// transaction created there.
type snapshot struct {
	path       string
	exists     bool
	content    []byte
	mode       os.FileMode
	isDir      bool
	isLink     bool
	linkTarget string
	// follow marks a snapshot taken through a symlink (a write). Restoring it
	// must write in place through the link instead of replacing the link.
	follow bool
}

// Transaction applies contained file system mutations and remembers enough
// state to put the original files back. It is not safe for concurrent use.
type Transaction struct {
	target      Target
	roots       Roots
	snapshots   map[string]*snapshot
	order       []string
	changes     []Change
	createdDirs []string
}

// NewTransaction creates a transaction that only touches paths inside roots.
// A nil target falls back to the local file system.
func NewTransaction(target Target, roots Roots) *Transaction {
	if target == nil {
		target = LocalTarget{}
	}

	return &Transaction{
		target:    target,
		roots:     append(Roots(nil), roots...),
		snapshots: make(map[string]*snapshot),
	}
}

// Write replaces the content of path in place, creating the file when it does
// not exist. Writing in place preserves a symlink at path or a file-level bind
// mount on the resolved file.
//
// When mode is zero the existing permission bits are kept for an existing file
// and defaultFileMode is used for a new one. The parent directory must already
// exist; Write never creates it. Write reports changed=false when the content
// and requested mode already match, so callers can skip reporting a no-op.
func (t *Transaction) Write(path string, content []byte, mode os.FileMode) (changed bool, err error) {
	cleanPath, err := t.validate(path)
	if err != nil {
		return false, err
	}

	info, statErr := t.target.Stat(cleanPath)
	exists := false
	switch {
	case statErr == nil:
		exists = true
	case os.IsNotExist(statErr):
		if err := t.requireParent(cleanPath); err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("fsx: stat %q: %w", cleanPath, statErr)
	}

	var oldContent []byte
	if exists {
		oldContent, err = t.target.ReadFile(cleanPath)
		if err != nil {
			return false, fmt.Errorf("fsx: read %q: %w", cleanPath, err)
		}
	}

	explicitMode := mode.Perm()
	effectiveMode := explicitMode
	if effectiveMode == 0 {
		if exists {
			effectiveMode = info.Mode().Perm()
		} else {
			effectiveMode = defaultFileMode
		}
	}

	contentChanged := !exists || !bytes.Equal(oldContent, content)
	modeChanged := explicitMode != 0 && (!exists || info.Mode().Perm() != explicitMode)
	if !contentChanged && !modeChanged {
		return false, nil
	}

	if err := t.takeSnapshot(cleanPath, true); err != nil {
		return false, err
	}

	if contentChanged {
		if err := t.target.WriteFile(cleanPath, content, effectiveMode); err != nil {
			return true, fmt.Errorf("fsx: write %q: %w", cleanPath, err)
		}
	}

	// A new file is chmod-ed explicitly so the requested mode is not filtered
	// by the process umask; an existing file is only chmod-ed when the caller
	// asked for a different mode.
	if !exists || modeChanged {
		if err := t.target.Chmod(cleanPath, effectiveMode); err != nil {
			return true, fmt.Errorf("fsx: chmod %q: %w", cleanPath, err)
		}
	}

	t.recordWrite(cleanPath, content)
	return true, nil
}

// Mkdir creates path and every missing parent, recording only the directories
// that did not exist before. A zero mode defaults to defaultDirMode.
func (t *Transaction) Mkdir(path string, mode os.FileMode) error {
	cleanPath, err := t.validate(path)
	if err != nil {
		return err
	}

	if mode == 0 {
		mode = defaultDirMode
	}

	planned, err := t.missingDirs(cleanPath)
	if err != nil {
		return err
	}
	if len(planned) == 0 {
		return nil
	}

	if err := t.target.MkdirAll(cleanPath, mode.Perm()); err != nil {
		// A failed MkdirAll may have created a prefix of the planned chain;
		// record it so Rollback can still clean up.
		t.adoptCreatedDirs(planned)
		return fmt.Errorf("fsx: mkdir %q: %w", cleanPath, err)
	}

	t.adoptCreatedDirs(planned)
	return nil
}

// Delete removes the file, symlink, or empty directory at path. A missing path
// is a no-op when missingOK is true; otherwise the underlying os error is
// returned. The previous state is snapshotted before removal.
func (t *Transaction) Delete(path string, missingOK bool) error {
	return t.removePath(path, missingOK, changeDelete)
}

// RemoveLink removes the symlink at path without following it. A missing path
// is a no-op when missingOK is true; otherwise the underlying os error is
// returned. The link itself, not its target, is snapshotted and restored.
func (t *Transaction) RemoveLink(path string, missingOK bool) error {
	return t.removePath(path, missingOK, changeDelete)
}

// Rename moves from to to using os.Rename semantics. Both paths are
// snapshotted before the move, and a missing source is always an error.
func (t *Transaction) Rename(from, to string) error {
	cleanFrom, err := t.validate(from)
	if err != nil {
		return err
	}
	cleanTo, err := t.validate(to)
	if err != nil {
		return err
	}
	if cleanFrom == cleanTo {
		return nil
	}

	if _, err := t.target.Lstat(cleanFrom); err != nil {
		if os.IsNotExist(err) {
			return err
		}
		return fmt.Errorf("fsx: rename source %q: %w", cleanFrom, err)
	}

	if err := t.takeSnapshot(cleanFrom, false); err != nil {
		return err
	}
	if err := t.takeSnapshot(cleanTo, false); err != nil {
		return err
	}

	if err := t.target.Rename(cleanFrom, cleanTo); err != nil {
		return fmt.Errorf("fsx: rename %q to %q: %w", cleanFrom, cleanTo, err)
	}

	t.changes = append(t.changes, Change{Type: changeDelete, Path: cleanFrom})
	t.recordCreatedPath(cleanTo)
	return nil
}

// Symlink creates a symlink at link pointing at target. Both the link path and
// the resolved target must stay inside the allowed roots. If link already
// exists, ErrConflict is returned unless replace is true, in which case the
// existing file or link is snapshotted and removed first.
func (t *Transaction) Symlink(link, target string, replace bool) error {
	cleanLink, err := t.validate(link)
	if err != nil {
		return err
	}
	if err := t.roots.ContainLinkTarget(cleanLink, target); err != nil {
		return err
	}

	linkExists := false
	if _, err := t.target.Lstat(cleanLink); err == nil {
		linkExists = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("fsx: stat %q: %w", cleanLink, err)
	}
	if linkExists && !replace {
		return fmt.Errorf("%w: %s", ErrConflict, cleanLink)
	}

	// Snapshot even a missing link so Rollback removes the link this
	// transaction is about to create.
	if err := t.takeSnapshot(cleanLink, false); err != nil {
		return err
	}
	if linkExists {
		if err := removeExisting(t.target, cleanLink); err != nil {
			return fmt.Errorf("fsx: remove existing %q: %w", cleanLink, err)
		}
	}

	if err := t.target.Symlink(target, cleanLink); err != nil {
		return fmt.Errorf("fsx: symlink %q -> %q: %w", cleanLink, target, err)
	}

	t.changes = append(t.changes, Change{Type: changeSymlink, Path: cleanLink})
	return nil
}

// Changes returns a copy of the changes applied so far. Rollback clears the
// list because the original state is no longer changed afterwards.
func (t *Transaction) Changes() []Change {
	if len(t.changes) == 0 {
		return nil
	}
	changes := make([]Change, len(t.changes))
	copy(changes, t.changes)
	return changes
}

// Rollback restores every snapshotted path in reverse order and then removes
// the directories the transaction created. It keeps going after a failure and
// joins every error, so a partially applied transaction is cleaned up as far
// as the file system allows. Rollback consumes the transaction and is safe to
// call more than once.
func (t *Transaction) Rollback() error {
	if t == nil {
		return nil
	}

	errs := make([]error, 0, len(t.order)+len(t.createdDirs))
	for i := len(t.order) - 1; i >= 0; i-- {
		path := t.order[i]
		snap := t.snapshots[path]
		if snap == nil {
			continue
		}
		if err := snap.restore(t.target); err != nil {
			errs = append(errs, fmt.Errorf("fsx: restore %q: %w", path, err))
		}
	}

	for i := len(t.createdDirs) - 1; i >= 0; i-- {
		dir := t.createdDirs[i]
		if err := t.target.Remove(dir); err != nil && !os.IsNotExist(err) {
			if isDirectoryNotEmpty(t.target, dir) {
				continue
			}
			errs = append(errs, fmt.Errorf("fsx: remove created directory %q: %w", dir, err))
		}
	}

	t.snapshots = make(map[string]*snapshot)
	t.order = nil
	t.changes = nil
	t.createdDirs = nil

	return errors.Join(errs...)
}

// validate rejects a path outside the allowed roots and returns its clean
// absolute form.
func (t *Transaction) validate(path string) (string, error) {
	if err := validateAbsolutePath(path); err != nil {
		return "", err
	}

	cleanPath := filepath.Clean(path)
	if err := t.roots.Contain(cleanPath); err != nil {
		return "", err
	}

	return cleanPath, nil
}

// requireParent reports an error unless the parent directory of path exists.
func (t *Transaction) requireParent(path string) error {
	parent := filepath.Dir(path)
	info, err := t.target.Stat(parent)
	if err != nil {
		return fmt.Errorf("fsx: parent directory of %q must exist: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("fsx: parent %q is not a directory", parent)
	}
	return nil
}

// removePath is the shared implementation of Delete and RemoveLink. The
// follow=false snapshot keeps the link itself, never its target.
func (t *Transaction) removePath(path string, missingOK bool, changeType string) error {
	cleanPath, err := t.validate(path)
	if err != nil {
		return err
	}

	if _, err := t.target.Lstat(cleanPath); err != nil {
		if os.IsNotExist(err) {
			if missingOK {
				return nil
			}
			return err
		}
		return fmt.Errorf("fsx: stat %q: %w", cleanPath, err)
	}

	if err := t.takeSnapshot(cleanPath, false); err != nil {
		return err
	}

	if err := t.target.Remove(cleanPath); err != nil {
		if missingOK && os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("fsx: remove %q: %w", cleanPath, err)
	}

	t.changes = append(t.changes, Change{Type: changeType, Path: cleanPath})
	return nil
}

// missingDirs returns the missing ancestors of path from the shallowest to
// path itself.
func (t *Transaction) missingDirs(path string) ([]string, error) {
	dirs := make([]string, 0)
	current := path
	for {
		if _, err := t.target.Lstat(current); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("fsx: stat %q: %w", current, err)
		}

		dirs = append(dirs, current)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}

	for i, j := 0, len(dirs)-1; i < j; i, j = i+1, j-1 {
		dirs[i], dirs[j] = dirs[j], dirs[i]
	}
	return dirs, nil
}

// adoptCreatedDirs records the planned directories that now exist as
// directories, in creation order.
func (t *Transaction) adoptCreatedDirs(planned []string) {
	for _, dir := range planned {
		info, err := t.target.Lstat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		t.createdDirs = append(t.createdDirs, dir)
		t.changes = append(t.changes, Change{Type: changeMkdir, Path: dir})
	}
}

// takeSnapshot captures path the first time the transaction touches it.
func (t *Transaction) takeSnapshot(path string, follow bool) error {
	if _, ok := t.snapshots[path]; ok {
		return nil
	}

	snap, err := captureSnapshot(t.target, path, follow)
	if err != nil {
		return fmt.Errorf("fsx: snapshot %q: %w", path, err)
	}

	t.snapshots[path] = snap
	t.order = append(t.order, path)
	return nil
}

// recordWrite appends a write change with the content digest.
func (t *Transaction) recordWrite(path string, content []byte) {
	sum := sha256.Sum256(content)
	t.changes = append(t.changes, Change{
		Type:   changeWrite,
		Path:   path,
		Size:   int64(len(content)),
		SHA256: hex.EncodeToString(sum[:]),
	})
}

// recordCreatedPath appends the change entry for a path that a rename just
// created, deriving the digest from the file now present at path.
func (t *Transaction) recordCreatedPath(path string) {
	info, err := t.target.Lstat(path)
	if err != nil {
		return
	}

	switch {
	case info.Mode()&os.ModeSymlink != 0:
		t.changes = append(t.changes, Change{Type: changeSymlink, Path: path})
	case info.IsDir():
		t.changes = append(t.changes, Change{Type: changeMkdir, Path: path})
	default:
		content, err := t.target.ReadFile(path)
		if err != nil {
			t.changes = append(t.changes, Change{Type: changeWrite, Path: path})
			return
		}
		t.recordWrite(path, content)
	}
}

// captureSnapshot records the current state of path. When follow is true the
// path is read through symlinks, which is the state a write mutates; otherwise
// the link itself is recorded.
func captureSnapshot(target Target, path string, follow bool) (*snapshot, error) {
	if follow {
		info, err := target.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return &snapshot{path: path, follow: true}, nil
			}
			return nil, err
		}
		if info.IsDir() {
			return &snapshot{
				path:   path,
				exists: true,
				mode:   info.Mode().Perm(),
				isDir:  true,
				follow: true,
			}, nil
		}

		content, err := target.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return &snapshot{
			path:    path,
			exists:  true,
			content: content,
			mode:    info.Mode().Perm(),
			follow:  true,
		}, nil
	}

	info, err := target.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &snapshot{path: path}, nil
		}
		return nil, err
	}

	snap := &snapshot{
		path:   path,
		exists: true,
		mode:   info.Mode().Perm(),
	}

	switch {
	case info.Mode()&os.ModeSymlink != 0:
		targetText, err := target.Readlink(path)
		if err != nil {
			return nil, err
		}
		snap.isLink = true
		snap.linkTarget = targetText
	case info.IsDir():
		snap.isDir = true
	default:
		content, err := target.ReadFile(path)
		if err != nil {
			return nil, err
		}
		snap.content = content
	}

	return snap, nil
}

// restore puts the snapshotted state of the path back.
func (s *snapshot) restore(target Target) error {
	if !s.exists {
		return removeExisting(target, s.path)
	}

	if s.isDir {
		if err := target.MkdirAll(s.path, s.mode); err != nil {
			return err
		}
		return target.Chmod(s.path, s.mode)
	}

	if s.isLink {
		if err := removeExisting(target, s.path); err != nil {
			return err
		}
		return target.Symlink(s.linkTarget, s.path)
	}

	// A write snapshot was taken through a symlink; restoring it must keep the
	// link and write in place. Snapshots taken without following may find a
	// different file type at the path, which has to be removed before the
	// original content can be recreated.
	if !s.follow {
		info, err := target.Lstat(s.path)
		switch {
		case err == nil:
			if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				if err := target.Remove(s.path); err != nil {
					return err
				}
			}
		case !os.IsNotExist(err):
			return err
		}
	}

	if err := target.WriteFile(s.path, s.content, s.mode); err != nil {
		return err
	}
	return target.Chmod(s.path, s.mode)
}

// removeExisting removes path and treats an already missing path as success.
func removeExisting(target Target, path string) error {
	if err := target.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// isDirectoryNotEmpty reports whether path is still a non-empty directory,
// which is the only removal failure Rollback tolerates for created dirs.
func isDirectoryNotEmpty(target Target, path string) bool {
	entries, err := target.ReadDir(path)
	return err == nil && len(entries) > 0
}
