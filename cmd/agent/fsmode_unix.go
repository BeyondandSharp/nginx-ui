//go:build !windows

package main

import (
	"errors"
	"os"
	"runtime"
)

// fsPlatformGOOS selects the path and file name rules of the host. Unix keeps
// exact path comparisons, literal "*" certificate directory names and plain
// enabled link names so Linux behaviour is unchanged.
const fsPlatformGOOS = runtime.GOOS

// fsCompareFileModes keeps the permission comparison of planApplyWrite so a
// write whose content is unchanged is still applied when the mode differs.
const fsCompareFileModes = true

// fsIsNotExist reports whether a filesystem lookup failed because the path
// does not exist. Unix only reports missing paths as ENOENT.
func fsIsNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist)
}

// fsRenameWithRetry renames oldpath to newpath. Unix rename does not have the
// transient sharing violations Windows has, so it runs once.
func fsRenameWithRetry(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}

// fsCreateSymlink creates linkPath as a symbolic link to target. Unix always
// supports symbolic links for the agent user.
func fsCreateSymlink(target, linkPath string) error {
	return os.Symlink(target, linkPath)
}

// fsLinkFallbackMatches reports whether path is a regular-file copy of
// linkTarget left by a symlink fallback. Unix always stores real symlinks.
func fsLinkFallbackMatches(path, linkTarget string) bool {
	return false
}
