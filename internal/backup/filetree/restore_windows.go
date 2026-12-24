//go:build windows

package filetree

// isPlatformBusyError reports whether err is one of the Windows errors that
// mean a file or directory is held open, so it cannot be renamed or removed:
// ERROR_SHARING_VIOLATION, ERROR_ACCESS_DENIED or ERROR_USER_MAPPED_FILE.
func isPlatformBusyError(err error) bool {
	return windowsDeviceBusyError(err)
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
