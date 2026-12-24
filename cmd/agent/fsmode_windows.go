//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// fsPlatformGOOS selects the Windows path and file name rules: paths are
// case-insensitive, separators are normalised, wildcard certificate directories
// use "#" and enabled links accept the ".conf" suffix.
const fsPlatformGOOS = "windows"

// fsCompareFileModes is false on Windows: FileMode.Perm only reports 0666 or
// 0444, so a write is a no-op when its content is unchanged, regardless of the
// requested mode.
const fsCompareFileModes = false

const (
	// fsRenameRetryAttempts and fsRenameRetryDelay bound the retry of a rename
	// that fails transiently while another process briefly holds a file. With
	// the linear backoff the worst case waits about 630ms.
	fsRenameRetryAttempts = 8
	fsRenameRetryDelay    = 20 * time.Millisecond
)

// fsIsNotExist reports whether a filesystem lookup failed because the path
// does not exist. Windows rejects names with characters such as "*" with
// ERROR_INVALID_NAME instead of reporting them as missing; such a name can
// neither exist nor be a symlink, so treat it as missing (issue #2067).
func fsIsNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_INVALID_NAME)
}

// fsRenameWithRetry renames oldpath to newpath, retrying sharing violations
// that nginx, an editor or an indexer can cause while the file is briefly open.
func fsRenameWithRetry(oldpath, newpath string) error {
	return fsRetryRename(
		func() error { return os.Rename(oldpath, newpath) },
		fsTransientRenameError,
		fsRenameRetryAttempts,
		fsRenameRetryDelay,
	)
}

// fsTransientRenameError reports the rename errors that are worth retrying.
func fsTransientRenameError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// fsCreateSymlink creates the enabled link at linkPath. Windows needs
// SeCreateSymbolicLinkPrivilege or Developer Mode for os.Symlink; without it
// the link target's content is written as a regular file at linkPath so the
// site is still enabled. The apply snapshot records that regular file and can
// remove or restore it like any other file.
func fsCreateSymlink(target, linkPath string) error {
	err := os.Symlink(target, linkPath)
	if err == nil || !fsSymlinkPrivilegeError(err) {
		return err
	}
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(linkPath), resolved)
	}
	content, readErr := os.ReadFile(resolved)
	if readErr != nil {
		return fmt.Errorf("create symbolic link failed (%v) and the link target cannot be read for a file copy: %w", err, readErr)
	}
	return writeFileAtomic(linkPath, content, 0o644)
}

// fsSymlinkPrivilegeError reports whether os.Symlink failed because the process
// is not allowed to create symbolic links.
func fsSymlinkPrivilegeError(err error) bool {
	return errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// fsLinkFallbackMatches reports whether path already holds the regular-file
// copy of linkTarget that fsCreateSymlink writes when symlinks are unavailable,
// so replaying the same symlink operation stays a no-op.
func fsLinkFallbackMatches(path, linkTarget string) bool {
	existing, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	resolved := linkTarget
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(path), resolved)
	}
	target, err := os.ReadFile(resolved)
	if err != nil {
		return false
	}
	return bytes.Equal(existing, target)
}
