package filetree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// CleanDirectoryPreservingStructure removes all files and subdirectories in a
// directory but preserves the directory itself. Entries that are mount points
// are cleared instead of removed.
func CleanDirectoryPreservingStructure(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())

		if err := RemoveOrClearPath(path, entry.IsDir()); err != nil {
			return err
		}
	}

	return nil
}

// RemoveOrClearPath removes a path. When the path is a busy mount point it is
// cleared instead, keeping the mount itself in place.
func RemoveOrClearPath(path string, isDir bool) error {
	// Try to remove the path first
	err := removeAllPath(path)
	if err == nil {
		return nil
	}

	// Handle removal failures
	if !IsDeviceBusyError(err) {
		return fmt.Errorf("failed to remove %s: %w", path, err)
	}

	// Device busy - check if it's a mount point or directory
	if !isDir {
		return fmt.Errorf("file is busy and cannot be removed: %s: %w", path, err)
	}

	return ClearDirectoryContents(path)
}

// IsMountPoint reports whether path is a mount point, by comparing device IDs
// or by looking it up in the mount table.
func IsMountPoint(path string) bool {
	if isDeviceDifferent(path) {
		return true
	}

	return isInMountTable(path)
}

// UnescapeOctal converts octal escape sequences like \040 to their character
// equivalents.
func UnescapeOctal(s string) string {
	var result strings.Builder

	for i := 0; i < len(s); i++ {
		if char, skip := TryParseOctal(s, i); skip > 0 {
			result.WriteByte(char)
			i += skip - 1 // -1 because loop will increment
			continue
		}
		result.WriteByte(s[i])
	}

	return result.String()
}

// TryParseOctal attempts to parse an octal escape sequence at position i.
// It returns (char, skip) where skip > 0 when parsing succeeded. The index
// must be within s.
func TryParseOctal(s string, i int) (byte, int) {
	if s[i] != '\\' || i+3 >= len(s) {
		return 0, 0
	}

	var char byte
	if _, err := fmt.Sscanf(s[i:i+4], "\\%03o", &char); err == nil {
		return char, 4
	}

	return 0, 0
}

// Windows error codes that mean a path is open elsewhere. They come from
// winerror.h; package syscall only declares ERROR_ACCESS_DENIED of them.
const (
	windowsErrorAccessDenied     = 5    // ERROR_ACCESS_DENIED
	windowsErrorSharingViolation = 32   // ERROR_SHARING_VIOLATION
	windowsErrorLockViolation    = 33   // ERROR_LOCK_VIOLATION
	windowsErrorUserMappedFile   = 1224 // ERROR_USER_MAPPED_FILE
)

// isWindowsDeviceBusyErrno reports whether errno is a Windows error code that
// means a path is held open. It is pure so the Windows matching can be tested
// on other platforms.
func isWindowsDeviceBusyErrno(errno uint32) bool {
	switch errno {
	case windowsErrorAccessDenied, windowsErrorSharingViolation, windowsErrorUserMappedFile:
		return true
	}
	return false
}

// windowsDeviceBusyError reports whether err carries one of the Windows busy
// error codes. os.Rename and os.RemoveAll wrap the syscall.Errno in an
// *os.LinkError or *os.PathError, so the error is unwrapped first.
func windowsDeviceBusyError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return isWindowsDeviceBusyErrno(uint32(errno))
}

// isWindowsTransientPathErrno reports whether errno is a Windows error code
// that a retried rename or remove can clear once another process closes its
// handle. It is pure so the Windows matching can be tested on other platforms.
func isWindowsTransientPathErrno(errno uint32) bool {
	switch errno {
	case windowsErrorAccessDenied, windowsErrorSharingViolation, windowsErrorLockViolation:
		return true
	}
	return false
}

// windowsTransientPathError reports whether err carries one of the transient
// Windows path error codes.
func windowsTransientPathError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return isWindowsTransientPathErrno(uint32(errno))
}

// IsDeviceBusyError reports whether err is a "device or resource busy" error.
// On Windows a sharing violation, access denied and a user-mapped file count
// as busy, so a directory held open by nginx or the log tailer can still fall
// back to clear-and-refill.
func IsDeviceBusyError(err error) bool {
	if err == nil {
		return false
	}

	if errno, ok := err.(syscall.Errno); ok && errno == syscall.EBUSY {
		return true
	}
	if isPlatformBusyError(err) {
		return true
	}

	errMsg := err.Error()
	return strings.Contains(errMsg, "device or resource busy") ||
		strings.Contains(errMsg, "resource busy")
}

// ClearDirectoryContents removes all files and subdirectories within a
// directory but preserves the directory itself. This is useful for cleaning
// mount points.
func ClearDirectoryContents(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())

		if err := RemoveOrClearPath(path, entry.IsDir()); err != nil {
			return fmt.Errorf("clear %s: %w", path, err)
		}
	}

	return nil
}
