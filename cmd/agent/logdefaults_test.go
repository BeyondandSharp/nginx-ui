package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

type defaultLogDirResponse struct {
	AccessLogDir  string `json:"access_log_dir"`
	AccessLogPath string `json:"access_log_path"`
	ErrorLogPath  string `json:"error_log_path"`
}

// TestLogDefaultsMatchDefaultLogDir guards the single source of truth between
// GET /api/agent/info's log_defaults and GET /api/nginx_log/default_log_dir.
// The controller site-log resolver uses the former while the log page uses the
// latter, so they must never drift apart (design/certs-logs-upgrade.md §3.6).
func TestLogDefaultsMatchDefaultLogDir(t *testing.T) {
	t.Run("explicit app.ini paths", func(t *testing.T) {
		s, confDir := newTestServer(t)
		logsDir := filepath.Join(confDir, "logs")
		writeTestFile(t, filepath.Join(logsDir, "access.log"), "a\n", 0o644)
		writeTestFile(t, filepath.Join(logsDir, "error.log"), "e\n", 0o644)

		info := decodeAgentInfo(t, s)
		dir := decodeDefaultLogDir(t, s)

		if dir.AccessLogPath != info.LogDefaults.Access {
			t.Fatalf("access log path mismatch: info=%q default_log_dir=%q",
				info.LogDefaults.Access, dir.AccessLogPath)
		}
		if dir.ErrorLogPath != info.LogDefaults.Error {
			t.Fatalf("error log path mismatch: info=%q default_log_dir=%q",
				info.LogDefaults.Error, dir.ErrorLogPath)
		}
		if want := filepath.Dir(info.LogDefaults.Access); dir.AccessLogDir != want {
			t.Fatalf("access_log_dir = %q, want %q", dir.AccessLogDir, want)
		}
	})

	t.Run("nginx -V paths and prefix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the fake nginx -V fixture is a Unix shell script")
		}
		s, _ := newTestServer(t)
		script := filepath.Join(t.TempDir(), "nginx")
		writeTestFile(t, script, `#!/bin/sh
echo "nginx version: nginx/1.25.3"
echo "configure arguments: --prefix=/usr/local/nginx --conf-path=/etc/nginx/nginx.conf --http-log-path=/var/log/nginx/access.log --error-log-path=/var/log/nginx/error.log"
`, 0o755)
		s.cfg.NginxSbinPath = script
		s.cfg.NginxAccessLogPath = ""
		s.cfg.NginxErrorLogPath = ""

		info := decodeAgentInfo(t, s)
		dir := decodeDefaultLogDir(t, s)

		if info.LogDefaults.Access != "/var/log/nginx/access.log" ||
			info.LogDefaults.Error != "/var/log/nginx/error.log" ||
			info.LogDefaults.Prefix != "/usr/local/nginx" {
			t.Fatalf("log_defaults = %+v", info.LogDefaults)
		}
		if dir.AccessLogPath != info.LogDefaults.Access ||
			dir.ErrorLogPath != info.LogDefaults.Error {
			t.Fatalf("default_log_dir = %+v, log_defaults = %+v", dir, info.LogDefaults)
		}
		if dir.AccessLogDir != "/var/log/nginx" {
			t.Fatalf("access_log_dir = %q", dir.AccessLogDir)
		}
		// The nginx prefix's logs directory is whitelisted even when nothing
		// exists there yet.
		if !s.logPathAllowed(filepath.Join("/usr/local/nginx", "logs", "site.log")) {
			t.Fatalf("a file below the nginx prefix logs directory should be allowed")
		}
		// The default directories are whitelisted, so a not-yet-created sibling
		// log is still accepted (the controller behaves the same way).
		if !s.logPathAllowed("/var/log/nginx/site.log") {
			t.Fatalf("a file in the default log directory should be allowed")
		}
	})
}

func TestIsWindowsAbsPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`C:\nginx\logs\access.log`, true},
		{`c:/nginx/logs/access.log`, true},
		{`C:\`, true},
		{`C:/`, true},
		{`\\server\share`, true},
		{`\\server\share\logs\access.log`, true},
		{`\\server\share\`, true},
		{`\\server`, false},
		{`\\server\`, false},
		{`\\`, false},
		{`C:nginx\logs`, false},
		{`C:`, false},
		{`\nginx\logs`, false},
		{`relative/logs`, false},
		{`/var/log/nginx/access.log`, false},
		{`\\?\C:\nginx\logs`, false},
		{`\\.\pipe\logs`, false},
	}
	for _, tc := range cases {
		if got := isWindowsAbsPath(tc.path); got != tc.want {
			t.Errorf("isWindowsAbsPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestIsAbsLogPath(t *testing.T) {
	native := filepath.Join(t.TempDir(), "access.log")
	cases := []struct {
		path string
		want bool
	}{
		{native, true},
		{`C:\nginx\logs\access.log`, true},
		{`C:/nginx/logs/access.log`, true},
		{`\\server\share\logs\access.log`, true},
		{`C:relative\logs`, false},
		{filepath.Join("relative", "logs"), false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isAbsLogPath(tc.path); got != tc.want {
			t.Errorf("isAbsLogPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestCleanLogPathWindowsPaths covers the pure lexical validation of Windows
// absolute log paths, which can be exercised from a Linux build host.
func TestCleanLogPathWindowsPaths(t *testing.T) {
	cases := []struct {
		path string
		want string
		ok   bool
	}{
		{`C:\nginx\logs\access.log`, `C:\nginx\logs\access.log`, true},
		{`C:/nginx/logs/access.log`, `C:\nginx\logs\access.log`, true},
		{`C:\nginx\logs\..\logs\access.log`, `C:\nginx\logs\access.log`, true},
		{`C:\..\logs\access.log`, `C:\logs\access.log`, true},
		{`C:\`, `C:\`, true},
		{`\\server\share\logs\access.log`, `\\server\share\logs\access.log`, true},
		{`\\server\share\logs\..\logs\access.log`, `\\server\share\logs\access.log`, true},
		{`\\server\share`, `\\server\share`, true},
		{`C:relative\logs`, "", false},
		{`relative\logs`, "", false},
	}
	for _, tc := range cases {
		cleaned, ok := cleanLogPath(tc.path)
		if ok != tc.ok || (ok && cleaned != tc.want) {
			t.Errorf("cleanLogPath(%q) = (%q, %v), want (%q, %v)", tc.path, cleaned, ok, tc.want, tc.ok)
		}
	}
}

func TestLogPathWindowsDirAndJoin(t *testing.T) {
	dirCases := []struct {
		path string
		want string
	}{
		{`C:\nginx\logs\access.log`, `C:\nginx\logs`},
		{`C:/nginx/logs/access.log`, `C:\nginx\logs`},
		{`C:\access.log`, `C:\`},
		{`C:\`, `C:\`},
		{`\\server\share\logs\access.log`, `\\server\share\logs`},
		{`\\server\share\access.log`, `\\server\share\`},
		{`\\server\share`, `\\server\share`},
	}
	for _, tc := range dirCases {
		if got := logPathDir(tc.path); got != tc.want {
			t.Errorf("logPathDir(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}

	joinCases := []struct {
		dir  string
		elem string
		want string
	}{
		{`C:\nginx`, "logs", `C:\nginx\logs`},
		{`C:/nginx/`, "logs", `C:\nginx\logs`},
		{`C:\`, "logs", `C:\logs`},
		{`\\server\share`, "logs", `\\server\share\logs`},
		{`\\server\share\`, "logs", `\\server\share\logs`},
	}
	for _, tc := range joinCases {
		if got := logPathJoin(tc.dir, tc.elem); got != tc.want {
			t.Errorf("logPathJoin(%q, %q) = %q, want %q", tc.dir, tc.elem, got, tc.want)
		}
	}
}

func TestLogScanDirsWindowsAbsolutePaths(t *testing.T) {
	t.Run("drive and UNC defaults", func(t *testing.T) {
		s, _ := newTestServer(t)
		s.cfg.NginxSbinPath = filepath.Join(t.TempDir(), "missing-nginx")
		s.cfg.NginxAccessLogPath = `C:\nginx\logs\access.log`
		s.cfg.NginxErrorLogPath = `\\server\share\logs\error.log`
		s.cfg.NginxLogDirWhiteList = []string{
			`D:/logs`,
			`\\server\share\extra`,
			`relative/logs`,
			`C:\nginx\logs`,
		}

		got := s.logScanDirs()
		want := []string{
			`D:\logs`,
			`\\server\share\extra`,
			`C:\nginx\logs`,
			`\\server\share\logs`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("logScanDirs() = %q, want %q", got, want)
		}
	})

	t.Run("case-insensitive dedup", func(t *testing.T) {
		s, _ := newTestServer(t)
		s.cfg.NginxSbinPath = filepath.Join(t.TempDir(), "missing-nginx")
		s.cfg.NginxAccessLogPath = ""
		s.cfg.NginxErrorLogPath = ""
		s.cfg.NginxLogDirWhiteList = []string{`C:\Nginx\Logs`, `c:\nginx\logs`}

		got := s.logScanDirs()
		want := []string{`C:\Nginx\Logs`}
		if !slices.Equal(got, want) {
			t.Fatalf("logScanDirs() = %q, want %q", got, want)
		}
	})
}

func decodeAgentInfo(t *testing.T, s *server) agentInfoResponse {
	t.Helper()
	recorder := doHandler(s.handleAgentInfo, http.MethodGet, "/api/agent/info", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/info = %d", recorder.Code)
	}
	var info agentInfoResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode agent info: %v", err)
	}
	return info
}

func decodeDefaultLogDir(t *testing.T, s *server) defaultLogDirResponse {
	t.Helper()
	recorder := doHandler(s.handleDefaultLogDir, http.MethodGet, "/api/nginx_log/default_log_dir", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/nginx_log/default_log_dir = %d", recorder.Code)
	}
	var dir defaultLogDirResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &dir); err != nil {
		t.Fatalf("decode default log dir: %v", err)
	}
	return dir
}
