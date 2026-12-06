package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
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
