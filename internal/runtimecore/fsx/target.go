// Package fsx implements a small, dependency-free file system transaction
// used by the minimal runtime core to apply nginx configuration, site, and
// certificate changes safely.
//
// The package deliberately depends only on the standard library and
// internal/pathutil so it can run without a database, a web framework, or any
// controller dependency. Every transaction operation is contained to a set of
// allowed roots and snapshots the previous state of a path before the first
// mutation, so a caller can restore the original file system when a later step
// (for example a configuration test or a reload) fails.
package fsx

import (
	"os"
	"path/filepath"
)

// Target abstracts the file system the transaction operates on. The local
// implementation wraps the os package, but the same transaction code can also
// drive an SFTP-backed or in-memory target in tests.
//
// Symlink names follow the os package convention: Symlink(oldname, newname)
// creates newname pointing at oldname.
type Target interface {
	ReadFile(string) ([]byte, error)
	WriteFile(string, []byte, os.FileMode) error
	ReadDir(string) ([]os.DirEntry, error)
	Stat(string) (os.FileInfo, error)
	Lstat(string) (os.FileInfo, error)
	Readlink(string) (string, error)
	Symlink(string, string) error
	Remove(string) error
	Rename(string, string) error
	MkdirAll(string, os.FileMode) error
	Chmod(string, os.FileMode) error
	EvalSymlinks(string) (string, error)
}

// LocalTarget implements Target against the local file system.
type LocalTarget struct{}

var _ Target = LocalTarget{}

// ReadFile returns the content of path, following symlinks.
func (LocalTarget) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// WriteFile replaces the content of path in place. Opening the existing file
// with O_WRONLY|O_CREATE|O_TRUNC keeps symlinks and file-level bind mounts
// intact; only the content of the resolved file changes.
func (LocalTarget) WriteFile(path string, content []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode.Perm())
	if err != nil {
		return err
	}

	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}

	return file.Close()
}

// ReadDir lists the directory entries of path.
func (LocalTarget) ReadDir(path string) ([]os.DirEntry, error) {
	return os.ReadDir(path)
}

// Stat returns the file information of path, following symlinks.
func (LocalTarget) Stat(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

// Lstat returns the file information of path without following symlinks.
func (LocalTarget) Lstat(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}

// Readlink returns the target text of the symlink at path.
func (LocalTarget) Readlink(path string) (string, error) {
	return os.Readlink(path)
}

// Symlink creates newname pointing at oldname.
func (LocalTarget) Symlink(oldname, newname string) error {
	return os.Symlink(oldname, newname)
}

// Remove removes the file, empty directory, or symlink at path.
func (LocalTarget) Remove(path string) error {
	return os.Remove(path)
}

// Rename renames oldpath to newpath.
func (LocalTarget) Rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}

// MkdirAll creates path and any missing parents.
func (LocalTarget) MkdirAll(path string, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o755
	}
	return os.MkdirAll(path, mode.Perm())
}

// Chmod changes the permission bits of path.
func (LocalTarget) Chmod(path string, mode os.FileMode) error {
	return os.Chmod(path, mode.Perm())
}

// EvalSymlinks returns the path with all existing symlinks resolved.
func (LocalTarget) EvalSymlinks(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
