//go:build unix

package filetree

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// isPlatformBusyError reports whether err carries a platform-specific busy
// error. Unix reports EBUSY, which IsDeviceBusyError already matches.
func isPlatformBusyError(err error) bool {
	return false
}

// renamePath renames oldpath to newpath. Unix rename has none of the transient
// sharing violations Windows reports, so it runs once.
func renamePath(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}

// removeAllPath removes path and its contents.
func removeAllPath(path string) error {
	return os.RemoveAll(path)
}

// syncDirectory opens a directory and flushes its metadata to stable storage.
func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// extractFileMode returns the permission bits used to create an extracted
// regular file. Unix keeps the archive permissions, defaulting to 0644.
func extractFileMode(mode os.FileMode) os.FileMode {
	return regularFileMode(mode)
}

// normalizeArchiveEntryNameSyntax validates the separator syntax of an archive
// entry name. Unix archives must use '/' separators.
func normalizeArchiveEntryNameSyntax(raw string) (string, bool) {
	if strings.Contains(raw, `\`) {
		return "", false
	}
	return raw, true
}

// normalizeArchiveSymlinkTargetSyntax validates the separator syntax of an
// archive symlink target. Unix targets must use '/' separators and must not
// carry a Windows volume prefix.
func normalizeArchiveSymlinkTargetSyntax(rawTarget string) (string, bool) {
	if strings.Contains(rawTarget, `\`) || hasWindowsVolumePrefix(rawTarget) {
		return "", false
	}
	return rawTarget, true
}

// isDeviceDifferent checks if path is on a different device than its parent
func isDeviceDifferent(path string) bool {
	var pathStat, parentStat syscall.Stat_t

	if syscall.Stat(path, &pathStat) != nil {
		return false
	}

	if syscall.Stat(filepath.Dir(path), &parentStat) != nil {
		return false
	}

	return pathStat.Dev != parentStat.Dev
}

// isInMountTable checks if path is listed in /proc/mounts
func isInMountTable(path string) bool {
	file, err := os.Open("/proc/mounts")
	if err != nil {
		return false
	}
	defer file.Close()

	cleanPath := filepath.Clean(path)
	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && UnescapeOctal(fields[1]) == cleanPath {
			return true
		}
	}

	return false
}
