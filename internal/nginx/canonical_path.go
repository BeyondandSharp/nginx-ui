package nginx

import "path/filepath"

// CanonicalPath resolves symlinks when possible and cleans the result, so a
// file reached through different paths is recognized as the same file.
func CanonicalPath(path string) string {
	if resolved, err := EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

// SamePath reports whether a and b name the same file, following symlinks.
func SamePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := EvalSymlinks(a)
	rb, errB := EvalSymlinks(b)
	return errA == nil && errB == nil && filepath.Clean(ra) == filepath.Clean(rb)
}
