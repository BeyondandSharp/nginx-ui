// Package pathutil contains small, dependency-free helpers for resolving and
// containing file system paths. It deliberately has no logger, database, or
// framework dependency so the minimal runtime core and agent can share it
// without pulling in the controller's dependency graph.
package pathutil

import (
	"os"
	"path/filepath"
	"strings"
)

// ResolveExistingSymlinks returns an absolute, cleaned path in which every
// existing component has been resolved through filepath.EvalSymlinks. The
// components that do not exist yet are appended lexically, so the result can
// still be used to decide whether a path that is about to be created stays
// inside a directory.
func ResolveExistingSymlinks(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	currentPath := filepath.Clean(absPath)
	tail := make([]string, 0)

	for {
		_, err = os.Lstat(currentPath)
		if err == nil {
			resolvedPath, err := filepath.EvalSymlinks(currentPath)
			if err != nil {
				return "", err
			}

			for i := len(tail) - 1; i >= 0; i-- {
				resolvedPath = filepath.Join(resolvedPath, tail[i])
			}

			return filepath.Clean(resolvedPath), nil
		}

		// A component that cannot exist (not found, or on Windows a name the
		// file system rejects such as "*.example.com") is kept lexically and
		// the walk continues with its parent, see IsNonexistentPathError.
		if !IsNonexistentPathError(err) {
			return "", err
		}

		parentPath := filepath.Dir(currentPath)
		if parentPath == currentPath {
			return currentPath, nil
		}

		tail = append(tail, filepath.Base(currentPath))
		currentPath = parentPath
	}
}

// IsUnderDirectory reports whether path is directory or lives below it. Both
// values are resolved through the existing symlinks first, so a link that
// points outside the directory cannot be used to escape a containment check.
func IsUnderDirectory(path, directory string) bool {
	ok, err := IsUnderDirectoryE(path, directory)
	if err != nil {
		return false
	}
	return ok
}

// IsUnderDirectoryE is IsUnderDirectory with the resolution error preserved.
// Callers that need to tell a permission problem from a rejected path should
// use this variant.
func IsUnderDirectoryE(path, directory string) (bool, error) {
	resolvedPath, err := ResolveExistingSymlinks(path)
	if err != nil {
		return false, err
	}

	resolvedDirectory, err := ResolveExistingSymlinks(directory)
	if err != nil {
		return false, err
	}

	resolvedPath = filepath.Clean(resolvedPath)
	resolvedDirectory = filepath.Clean(resolvedDirectory)

	if resolvedPath == resolvedDirectory {
		return true, nil
	}

	resolvedDirectory += string(filepath.Separator)
	return strings.HasPrefix(resolvedPath, resolvedDirectory), nil
}

// FileExists reports whether path exists. A permission error counts as
// existing, matching the historical helper behavior used by the controller.
func FileExists(path string) bool {
	_, err := os.Stat(path)
	return !os.IsNotExist(err)
}

// SymbolLinkExists reports whether path exists, including a dangling symlink.
func SymbolLinkExists(path string) bool {
	_, err := os.Lstat(path)
	return !os.IsNotExist(err)
}
