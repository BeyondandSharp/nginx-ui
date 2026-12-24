package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Pure filesystem helpers whose behaviour depends on the host operating
// system only through an explicit goos argument, so the Windows rules can be
// unit tested from Linux. The platform wrappers live in fsmode_unix.go and
// fsmode_windows.go.

// fsEnabledLinkSuffix is the suffix Windows nginx configurations that include
// sites-enabled/*.conf expect on an enabled link (nginx.GetConfSymlinkPath).
const fsEnabledLinkSuffix = ".conf"

// fsPathKey returns a comparable form of path for goos. On Windows paths are
// case-insensitive and "/" and "\" are interchangeable separators.
func fsPathKey(path, goos string) string {
	if goos != "windows" {
		return path
	}
	return strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
}

// fsSamePath reports whether a and b name the same path for goos.
func fsSamePath(a, b, goos string) bool {
	return fsPathKey(a, goos) == fsPathKey(b, goos)
}

// fsPathWithin reports whether path is directory or below it for goos. Callers
// resolve symlinks and clean both paths first.
func fsPathWithin(path, directory, goos string) bool {
	if goos != "windows" {
		if path == directory {
			return true
		}
		return strings.HasPrefix(path, directory+string(filepath.Separator))
	}
	foldedPath := fsPathKey(path, goos)
	foldedDirectory := fsPathKey(directory, goos)
	if foldedPath == foldedDirectory {
		return true
	}
	if strings.HasSuffix(foldedDirectory, "/") {
		return strings.HasPrefix(foldedPath, foldedDirectory)
	}
	return strings.HasPrefix(foldedPath, foldedDirectory+"/")
}

// fsSameSymlinkTarget reports whether two link targets point at the same path
// once resolved relative to the link, following the case and separator rules
// of goos.
func fsSameSymlinkTarget(linkPath, first, second, goos string) bool {
	normalize := func(value string) string {
		if goos == "windows" {
			return strings.ReplaceAll(value, `\`, "/")
		}
		return value
	}
	link := normalize(linkPath)
	resolve := func(target string) string {
		target = normalize(target)
		if filepath.IsAbs(target) {
			return filepath.Clean(target)
		}
		return filepath.Clean(filepath.Join(filepath.Dir(link), target))
	}
	return fsSamePath(resolve(first), resolve(second), goos)
}

// fsTargetCertificateDirName adapts a derived certificate directory name to
// the file name rules of goos, mirroring internal/cert.targetCertificateDirName.
// Windows does not allow "*" in file names, so wildcard certificates use "#".
func fsTargetCertificateDirName(name, goos string) string {
	if goos != "windows" {
		return name
	}
	return strings.ReplaceAll(name, "*", "#")
}

// fsMapCertificatePath maps "*" to "#" in the directory part of a certificate
// path on Windows. Certificate file names are left untouched. A controller
// that derived the directory for a non-Windows target still sends "*", while
// Windows can only create the "#" directory.
func fsMapCertificatePath(path, goos string) string {
	if goos != "windows" || !strings.Contains(path, "*") {
		return path
	}
	index := strings.LastIndexAny(path, `/\`)
	if index <= 0 {
		return path
	}
	directory := strings.ReplaceAll(path[:index], "*", "#")
	return directory + path[index:]
}

// fsEnabledLinkNames returns the file names in sites-enabled or streams-enabled
// that may represent the enabled entry for name, in preference order. Windows
// deployments whose nginx includes "sites-enabled/*.conf" use a ".conf" suffix,
// while the controller sends the plain site name; accept both.
func fsEnabledLinkNames(name, goos string) []string {
	if goos != "windows" {
		return []string{name}
	}
	return []string{name, name + fsEnabledLinkSuffix}
}

// fsEnabledLinkBaseNames returns the available file names an enabled link named
// linkName may point at. On Windows "<name>.conf" may point at the controller's
// target "<name>" or at "<name>.conf".
func fsEnabledLinkBaseNames(linkName, goos string) []string {
	if goos != "windows" || len(linkName) <= len(fsEnabledLinkSuffix) ||
		!strings.EqualFold(linkName[len(linkName)-len(fsEnabledLinkSuffix):], fsEnabledLinkSuffix) {
		return []string{linkName}
	}
	return []string{linkName, linkName[:len(linkName)-len(fsEnabledLinkSuffix)]}
}

// fsModeMatches reports whether an existing file's mode satisfies wanted. On
// Windows FileMode.Perm is only 0666 or 0444, so compareModes is false there and
// the content alone decides whether a write is a no-op.
func fsModeMatches(existing, wanted os.FileMode, compareModes bool) bool {
	if !compareModes {
		return true
	}
	return existing.Perm() == wanted.Perm()
}

// fsRetryRename runs rename and retries a bounded number of times while
// retryable reports a transient error. The callbacks keep the loop testable on
// every platform.
func fsRetryRename(rename func() error, retryable func(error) bool, attempts int, delay time.Duration) error {
	if attempts < 1 {
		attempts = 1
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if err = rename(); err == nil || !retryable(err) || attempt == attempts-1 {
			return err
		}
		if delay > 0 {
			time.Sleep(delay * time.Duration(attempt+1))
		}
	}
	return err
}

// fsHostPathKey folds path according to the host operating system.
func fsHostPathKey(path string) string {
	return fsPathKey(path, fsPlatformGOOS)
}

// fsHostSamePath reports whether a and b name the same path on the host.
func fsHostSamePath(a, b string) bool {
	return fsSamePath(a, b, fsPlatformGOOS)
}

// fsHostPathWithin reports whether path is directory or below it on the host.
func fsHostPathWithin(path, directory string) bool {
	return fsPathWithin(path, directory, fsPlatformGOOS)
}

// fsHostSameSymlinkTarget reports whether two link targets are equal on the host.
func fsHostSameSymlinkTarget(linkPath, first, second string) bool {
	return fsSameSymlinkTarget(linkPath, first, second, fsPlatformGOOS)
}

// fsHostTargetCertificateDirName applies the host certificate name rules.
func fsHostTargetCertificateDirName(name string) string {
	return fsTargetCertificateDirName(name, fsPlatformGOOS)
}

// fsHostMapCertificatePath applies the host certificate path rules.
func fsHostMapCertificatePath(path string) string {
	return fsMapCertificatePath(path, fsPlatformGOOS)
}

// fsHostEnabledLinkNames returns the host enabled link name candidates.
func fsHostEnabledLinkNames(name string) []string {
	return fsEnabledLinkNames(name, fsPlatformGOOS)
}

// fsHostEnabledLinkBaseNames returns the host enabled link target candidates.
func fsHostEnabledLinkBaseNames(linkName string) []string {
	return fsEnabledLinkBaseNames(linkName, fsPlatformGOOS)
}

// fsHostModeMatches compares file modes according to the host rules.
func fsHostModeMatches(existing, wanted os.FileMode) bool {
	return fsModeMatches(existing, wanted, fsCompareFileModes)
}
