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
		candidates = append(candidates, filepath.Dir(defaults.Access))
	}
	if defaults.Error != "" {
		candidates = append(candidates, filepath.Dir(defaults.Error))
	}
	if defaults.Prefix != "" {
		candidates = append(candidates, filepath.Join(defaults.Prefix, "logs"))
	}

	dirs := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		cleaned := filepath.Clean(candidate)
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		dirs = append(dirs, cleaned)
	}
	return dirs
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
	if !filepath.IsAbs(path) {
		return "", false
	}
	cleaned := filepath.Clean(path)
	for _, segment := range strings.Split(cleaned, string(filepath.Separator)) {
		if segment == ".." {
			return "", false
		}
	}
	return cleaned, true
}
