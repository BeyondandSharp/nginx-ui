package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// logDefaults is the single source of truth for the log paths the agent
// advertises to the controller. GET /api/agent/info exposes it as
// log_defaults, and the log endpoints (agent-logs, Stage 2) must read the same
// values through this type.
type logDefaults struct {
	Access string `json:"access"`
	Error  string `json:"error"`
	Prefix string `json:"prefix"`
}

// logDefaults resolves the access log, error log and nginx prefix the same way
// the nginx controller does: explicit app.ini values first, then the paths
// compiled into nginx (nginx -V).
func (s *server) logDefaults() logDefaults {
	return logDefaults{
		Access: s.nginx.accessLogPath(),
		Error:  s.nginx.errorLogPath(),
		// --prefix is the configure-time prefix. Relative access_log paths in
		// site configs resolve against it, which the controller needs to scan
		// the log directives of a site.
		Prefix: s.nginx.buildArgs()["prefix"],
	}
}

// logScanDirs returns the whitelist directories in their configured (literal)
// form, in the order the controller's valid_path.go merges them:
//
//  1. [nginx] LogDirWhiteList entries,
//  2. the directories of the default access and error logs,
//  3. <nginx prefix>/logs.
//
// Relative entries are ignored: a whitelist directory must be absolute
// (design/certs-logs-upgrade.md §3.3). The result is deduplicated and is meant
// for directory scans, which should not walk the same directory twice through
// a symlink.
func (s *server) logScanDirs() []string {
	candidates := make([]string, 0, len(s.cfg.NginxLogDirWhiteList)+3)
	candidates = append(candidates, s.cfg.NginxLogDirWhiteList...)

	defaults := s.logDefaults()
	if defaults.Access != "" {
		candidates = append(candidates, logPathDir(defaults.Access))
	}
	if defaults.Error != "" {
		candidates = append(candidates, logPathDir(defaults.Error))
	}
	if defaults.Prefix != "" {
		candidates = append(candidates, logPathJoin(defaults.Prefix, "logs"))
	}

	dirs := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || !isAbsLogPath(candidate) {
			continue
		}
		cleaned := logPathClean(candidate)
		key := logPathKey(cleaned)
		if seen[key] {
			continue
		}
		seen[key] = true
		dirs = append(dirs, cleaned)
	}
	return dirs
}

// isWindowsAbsPath reports whether path is an absolute Windows path: a
// drive-letter path ("C:\nginx\logs", "C:/nginx/logs") or a UNC path
// ("\\server\share\logs"). Device namespaces ("\\?\", "\\.\") are left to the
// host filepath implementation. The check is lexical so Windows paths can be
// recognized and tested on any build host.
func isWindowsAbsPath(path string) bool {
	if len(path) >= 3 && isDriveLetter(path[0]) && path[1] == ':' && isWindowsPathSeparator(path[2]) {
		return true
	}
	if len(path) < 2 || path[0] != '\\' || path[1] != '\\' {
		return false
	}
	if len(path) >= 4 && (path[2] == '?' || path[2] == '.') && path[3] == '\\' {
		return false
	}
	host, afterHost, found := cutWindowsPathComponent(path[2:])
	if !found || host == "" {
		return false
	}
	share, _, _ := cutWindowsPathComponent(afterHost)
	return share != ""
}

// isAbsLogPath reports whether path is absolute on this host or written as an
// absolute Windows path.
func isAbsLogPath(path string) bool {
	return filepath.IsAbs(path) || isWindowsAbsPath(path)
}

// logPathClean cleans a log path. Native paths use filepath.Clean; Windows
// paths are normalized lexically so drive-letter and UNC paths behave the same
// on every build host.
func logPathClean(path string) string {
	if !isWindowsAbsPath(path) {
		return filepath.Clean(path)
	}
	volume, rest, rootTrailing := splitWindowsVolume(path)
	parts := windowsPathParts(rest)
	if len(parts) == 0 {
		if strings.HasPrefix(volume, `\\`) && !rootTrailing && rest == "" {
			return volume
		}
		return volume + `\`
	}
	return volume + `\` + strings.Join(parts, `\`)
}

// logPathDir returns the directory part of a log path, matching filepath.Dir
// for native paths and Windows path semantics for drive-letter and UNC paths.
func logPathDir(path string) string {
	if !isWindowsAbsPath(path) {
		return filepath.Dir(path)
	}
	cleaned := logPathClean(path)
	volume, rest, rootTrailing := splitWindowsVolume(cleaned)
	if rest == "" {
		if rootTrailing {
			return volume + `\`
		}
		return volume
	}
	last := -1
	for i := len(rest) - 1; i >= 0; i-- {
		if isWindowsPathSeparator(rest[i]) {
			last = i
			break
		}
	}
	parts := windowsPathParts(rest[:last+1])
	if len(parts) == 0 {
		return volume + `\`
	}
	return volume + `\` + strings.Join(parts, `\`)
}

// logPathJoin joins a log directory and a child name, matching filepath.Join
// for native paths and Windows path semantics for drive-letter and UNC paths.
func logPathJoin(dir, elem string) string {
	if !isWindowsAbsPath(dir) {
		return filepath.Join(dir, elem)
	}
	cleaned := logPathClean(dir)
	elem = strings.TrimLeft(elem, `\/`)
	if elem == "" {
		return cleaned
	}
	if strings.HasSuffix(cleaned, `\`) {
		return logPathClean(cleaned + elem)
	}
	return logPathClean(cleaned + `\` + elem)
}

// logPathKey returns the deduplication key for a cleaned log path. Windows
// paths are case-insensitive, so they are folded to lower case.
func logPathKey(path string) string {
	if isWindowsAbsPath(path) {
		return strings.ToLower(path)
	}
	return path
}

// splitWindowsVolume splits an absolute Windows path into its volume ("C:" or
// "\\server\share") and the remaining rooted path. rootTrailing reports that a
// UNC root was written with a trailing separator, which Clean keeps.
func splitWindowsVolume(path string) (volume, rest string, rootTrailing bool) {
	if len(path) >= 2 && isDriveLetter(path[0]) && path[1] == ':' {
		return path[:2], path[2:], true
	}
	host, afterHost, _ := cutWindowsPathComponent(path[2:])
	share, afterShare, shareSeparator := cutWindowsPathComponent(afterHost)
	volume = `\\` + host + `\` + share
	if shareSeparator {
		rootTrailing = true
		if afterShare != "" {
			rest = `\` + afterShare
		}
	}
	return volume, rest, rootTrailing
}

// windowsPathParts splits a Windows path remainder into clean components,
// dropping empty and "." elements and resolving ".." against the path root.
func windowsPathParts(rest string) []string {
	parts := make([]string, 0, 4)
	for rest != "" {
		i := 0
		for i < len(rest) && isWindowsPathSeparator(rest[i]) {
			i++
		}
		rest = rest[i:]
		if rest == "" {
			break
		}
		j := 0
		for j < len(rest) && !isWindowsPathSeparator(rest[j]) {
			j++
		}
		switch segment := rest[:j]; segment {
		case ".":
		case "..":
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
		default:
			parts = append(parts, segment)
		}
		rest = rest[j:]
	}
	return parts
}

func cutWindowsPathComponent(path string) (component, rest string, found bool) {
	for i := 0; i < len(path); i++ {
		if isWindowsPathSeparator(path[i]) {
			return path[:i], path[i+1:], true
		}
	}
	return path, "", false
}

func isDriveLetter(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

func isWindowsPathSeparator(b byte) bool {
	return b == '\\' || b == '/'
}

// logPathAllowed reports whether the agent may serve the given log file.
//
// The path must be absolute, free of traversal segments and inside one of the
// whitelist directories: [nginx] LogDirWhiteList, the default log directories,
// or <nginx prefix>/logs. Symlinks are resolved before the containment check,
// so a link inside a whitelisted directory cannot reach a file outside it. An
// existing path must be a regular file after resolution; a missing path is
// accepted when its literal form is whitelisted, because nginx may create it
// later (the controller allows this too, see internal/nginx_log/utils/
// valid_path.go). Directories, FIFOs and device nodes are refused.
func (s *server) logPathAllowed(path string) bool {
	cleaned, ok := cleanLogPath(path)
	if !ok {
		return false
	}
	if !s.logPathUnderWhiteList(cleaned) {
		return false
	}

	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// The file does not exist (or is a dangling symlink); the literal
			// whitelist check above is all we can do.
			return true
		}
		return false
	}
	if !s.logPathUnderWhiteList(resolved) {
		return false
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// logPathUnderWhiteList reports whether path is inside one of the whitelisted
// directories. Both sides are resolved through their existing symlinks by
// isUnderDirectory, so a whitelist entry that is itself a symlink still works.
func (s *server) logPathUnderWhiteList(path string) bool {
	for _, dir := range s.logScanDirs() {
		if isUnderDirectory(path, dir) {
			return true
		}
	}
	return false
}

// cleanLogPath validates the lexical form of a request supplied log path. It
// deliberately does not touch the filesystem.
func cleanLogPath(path string) (string, bool) {
	if path == "" || len(path) > nginxLogMaxPathLength {
		return "", false
	}
	if strings.ContainsRune(path, 0) {
		return "", false
	}
	if !isAbsLogPath(path) {
		return "", false
	}
	cleaned := logPathClean(path)
	for _, segment := range strings.Split(cleaned, string(filepath.Separator)) {
		if segment == ".." {
			return "", false
		}
	}
	return cleaned, true
}
