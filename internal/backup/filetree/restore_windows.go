//go:build windows

package filetree

import (
	"os"
	"time"
)

const (
	windowsPathRetryAttempts = 8
	windowsPathRetryDelay    = 20 * time.Millisecond
)

// retryWindowsPathOp retries op while it fails with a transient Windows
// sharing error, as when nginx, an editor or an indexer briefly holds a file.
// A permanent error is returned after the bounded wait.
func retryWindowsPathOp(op func() error) error {
	var err error
	for attempt := 0; attempt < windowsPathRetryAttempts; attempt++ {
		err = op()
		if err == nil || !windowsTransientPathError(err) {
			return err
		}
		time.Sleep(windowsPathRetryDelay)
	}
	return err
}

// renamePath renames oldpath to newpath, retrying transient sharing errors.
func renamePath(oldpath, newpath string) error {
	return retryWindowsPathOp(func() error { return os.Rename(oldpath, newpath) })
}

// removeAllPath removes path and its contents, retrying transient sharing
// errors so a short-lived handle does not leave the rollback tree behind.
func removeAllPath(path string) error {
	return retryWindowsPathOp(func() error { return os.RemoveAll(path) })
}

// isPlatformBusyError reports whether err is one of the Windows errors that
// mean a file or directory is held open, so it cannot be renamed or removed:
// ERROR_SHARING_VIOLATION, ERROR_ACCESS_DENIED or ERROR_USER_MAPPED_FILE.
func isPlatformBusyError(err error) bool {
	return windowsDeviceBusyError(err)
}

// syncDirectory is a no-op on Windows. FlushFileBuffers on a directory handle
// fails with ERROR_ACCESS_DENIED, and Windows offers no equivalent directory
// metadata durability primitive here.
func syncDirectory(string) error {
	return nil
}

// extractFileMode returns the permission bits used to create an extracted
// regular file. Windows maps a missing owner-write bit to the read-only file
// attribute, which would leave restored configuration files read-only, so the
// Windows mode always keeps the write bit.
func extractFileMode(mode os.FileMode) os.FileMode {
	return windowsExtractFileMode(mode)
}

// normalizeArchiveEntryNameSyntax accepts native Windows separators in an
// archive entry name and returns the slash form the archive policy expects.
func normalizeArchiveEntryNameSyntax(raw string) (string, bool) {
	return windowsArchiveEntryNameSyntax(raw), true
}

// normalizeArchiveSymlinkTargetSyntax accepts native Windows separators in an
// archive symlink target and returns the slash form the archive policy expects.
func normalizeArchiveSymlinkTargetSyntax(rawTarget string) (string, bool) {
	return windowsSymlinkTargetSyntax(rawTarget)
}

// isDeviceDifferent always returns false on Windows
// Windows mount points work differently and are not a concern for this use case
func isDeviceDifferent(path string) bool {
	return false
}

// isInMountTable always returns false on Windows
// /proc/mounts doesn't exist on Windows
func isInMountTable(path string) bool {
	return false
}
