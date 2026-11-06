//go:build windows

package helper

import "github.com/0xJacky/Nginx-UI/internal/pathutil"

// IsNonexistentPathError reports whether err from os.Stat or os.Lstat means
// that the path does not exist on the file system. See the pathutil variant
// for the Windows names that are reported as nonexistent.
func IsNonexistentPathError(err error) bool {
	return pathutil.IsNonexistentPathError(err)
}
