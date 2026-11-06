package fsx

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/pathutil"
)

var (
	// ErrPathNotAllowed is returned when a path escapes every allowed root.
	ErrPathNotAllowed = errors.New("path is outside the allowed roots")
	// ErrInvalidPath is returned for relative paths, NUL bytes, empty link
	// targets, and paths longer than the platform path limit.
	ErrInvalidPath = errors.New("invalid path")
	// ErrConflict is returned when a symlink operation would replace an
	// existing path without being told to.
	ErrConflict = errors.New("target already exists")
)

// maxPathLength bounds the accepted path length. It matches the historical
// Windows MAX_PATH limit and keeps hostile or corrupted input from reaching
// the target.
const maxPathLength = 4096

// Roots is the set of absolute directories a transaction may touch. An empty
// Roots allows nothing, so a caller that forgets to configure roots fails
// closed instead of writing anywhere on the host.
type Roots []string

// NewRoots normalizes the given directories. Relative, empty, NUL-containing,
// and over-long entries are dropped, because a root that cannot be expressed
// as an absolute path cannot contain an absolute path safely.
func NewRoots(paths ...string) Roots {
	roots := make(Roots, 0, len(paths))
	for _, path := range paths {
		if !isAbsolutePath(path) {
			continue
		}
		roots = append(roots, filepath.Clean(path))
	}
	return roots
}

// Contain reports whether path is an absolute path that stays inside at least
// one root. Existing symlinks in both the path and the roots are resolved
// first, so a link that points outside a root cannot be used to escape the
// containment check.
func (r Roots) Contain(path string) error {
	if err := validateAbsolutePath(path); err != nil {
		return err
	}

	cleanPath := filepath.Clean(path)
	var resolutionErr error

	for _, root := range r {
		// Roots is an exported slice, so a caller can bypass NewRoots. Ignore
		// unusable entries instead of resolving them against the process cwd.
		if !isAbsolutePath(root) {
			continue
		}

		contained, err := pathutil.IsUnderDirectoryE(cleanPath, root)
		if err != nil {
			// A broken root must not hide a valid one further down the list.
			resolutionErr = err
			continue
		}
		if contained {
			return nil
		}
	}

	if resolutionErr != nil {
		return fmt.Errorf("%w: %s: %w", ErrPathNotAllowed, path, resolutionErr)
	}

	return fmt.Errorf("%w: %s", ErrPathNotAllowed, path)
}

// ContainLinkTarget reports whether the target text of a symlink stays inside
// the allowed roots. A relative target is resolved against the directory that
// holds the link, which is how the kernel interprets it. Empty targets and
// targets containing a NUL byte are rejected.
func (r Roots) ContainLinkTarget(linkPath, target string) error {
	if err := validateAbsolutePath(linkPath); err != nil {
		return err
	}
	if target == "" {
		return fmt.Errorf("%w: link target is empty", ErrInvalidPath)
	}
	if strings.ContainsRune(target, '\x00') {
		return fmt.Errorf("%w: link target contains a NUL byte", ErrInvalidPath)
	}
	if len(target) > maxPathLength {
		return fmt.Errorf("%w: link target is longer than %d bytes", ErrInvalidPath, maxPathLength)
	}

	resolvedTarget := target
	if !filepath.IsAbs(resolvedTarget) {
		resolvedTarget = filepath.Join(filepath.Dir(filepath.Clean(linkPath)), target)
	}

	return r.Contain(resolvedTarget)
}

// validateAbsolutePath checks the basic shape of a path before it is resolved
// or used. It rejects relative paths, NUL bytes, and over-long input.
func validateAbsolutePath(path string) error {
	if path == "" {
		return fmt.Errorf("%w: path is empty", ErrInvalidPath)
	}
	if strings.ContainsRune(path, '\x00') {
		return fmt.Errorf("%w: path contains a NUL byte", ErrInvalidPath)
	}
	if len(path) > maxPathLength {
		return fmt.Errorf("%w: path is longer than %d bytes", ErrInvalidPath, maxPathLength)
	}
	if !isAbsolutePath(path) {
		return fmt.Errorf("%w: path must be absolute: %q", ErrInvalidPath, path)
	}
	return nil
}

// isAbsolutePath reports whether path is non-empty, absolute, and free of NUL
// bytes. It is also used to normalize roots.
func isAbsolutePath(path string) bool {
	if path == "" || strings.ContainsRune(path, '\x00') || len(path) > maxPathLength {
		return false
	}
	return filepath.IsAbs(path)
}
