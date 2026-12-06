package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentproto"
)

type agentInfoResponse struct {
	AgentMode     bool        `json:"agent_mode"`
	AgentProtocol int         `json:"agent_protocol"`
	Version       string      `json:"version"`
	Capabilities  []string    `json:"capabilities"`
	ConfDir       string      `json:"conf_dir"`
	LogDefaults   logDefaults `json:"log_defaults"`
}

func newRoutedTestServer(t *testing.T) *server {
	t.Helper()
	s, _ := newTestServer(t)
	s.cfg.NodeSecret = "test-node-secret"
	store, err := openCredentialStore(filepath.Join(s.cfg.DataDir, "agent-credentials.json"))
	if err != nil {
		t.Fatalf("credential store: %v", err)
	}
	s.auth = newAuthenticator(s.cfg, store)
	return s
}

func TestAgentInfoProtocolCaps(t *testing.T) {
	s, confDir := newTestServer(t)
	script := filepath.Join(t.TempDir(), "nginx")
	writeTestFile(t, script, `#!/bin/sh
echo "nginx version: nginx/1.25.3"
echo "configure arguments: --prefix=/usr/local/nginx --conf-path=/etc/nginx/nginx.conf --http-log-path=/var/log/nginx/access.log --error-log-path=/var/log/nginx/error.log"
`, 0o755)
	s.cfg.NginxSbinPath = script
	s.cfg.NginxAccessLogPath = ""
	s.cfg.NginxErrorLogPath = ""
	t.Setenv("NGINX_UI_AGENT_VERSION", "v9.9.9-test")

	recorder := doHandler(s.handleAgentInfo, http.MethodGet, "/api/agent/info", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var info agentInfoResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode info: %v", err)
	}
	if !info.AgentMode {
		t.Fatalf("agent_mode = false")
	}
	if info.AgentProtocol != agentproto.Protocol {
		t.Fatalf("agent_protocol = %d, want agentproto.Protocol %d", info.AgentProtocol, agentproto.Protocol)
	}
	if agentproto.Protocol != 2 {
		t.Fatalf("agentproto.Protocol = %d, want the wire protocol 2", agentproto.Protocol)
	}
	if !reflect.DeepEqual(info.Capabilities, agentproto.Capabilities()) {
		t.Fatalf("capabilities = %v, want %v", info.Capabilities, agentproto.Capabilities())
	}
	if info.Version != "v9.9.9-test" {
		t.Fatalf("version = %q", info.Version)
	}
	if info.ConfDir != confDir {
		t.Fatalf("conf_dir = %q, want %q", info.ConfDir, confDir)
	}
	if info.LogDefaults.Access != "/var/log/nginx/access.log" ||
		info.LogDefaults.Error != "/var/log/nginx/error.log" ||
		info.LogDefaults.Prefix != "/usr/local/nginx" {
		t.Fatalf("log_defaults = %+v", info.LogDefaults)
	}
}

func TestLogPathAllowed(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	accessLog := filepath.Join(logsDir, "access.log")
	otherLog := filepath.Join(logsDir, "other.log")
	writeTestFile(t, accessLog, "access\n", 0o644)
	writeTestFile(t, otherLog, "other\n", 0o644)

	// The default paths are allowed, and so are other regular files in their
	// directory: a site's own log lives next to the default one and the
	// controller's whitelist (internal/nginx_log/utils/valid_path.go) treats
	// the directory the same way.
	if !s.logPathAllowed(accessLog) {
		t.Fatalf("default access log should be allowed")
	}
	if !s.logPathAllowed(filepath.Join(logsDir, "error.log")) {
		t.Fatalf("default error log should be allowed")
	}
	if !s.logPathAllowed(otherLog) {
		t.Fatalf("a regular file in the default log directory should be allowed")
	}

	// Outside the default/whitelisted directories nothing is allowed.
	if s.logPathAllowed(filepath.Join(confDir, "nginx.conf")) {
		t.Fatalf("a path outside the log directories should be refused")
	}

	// Directories and special files are refused.
	if s.logPathAllowed(logsDir) {
		t.Fatalf("a directory should be refused")
	}
	if runtime.GOOS != "windows" {
		fifo := filepath.Join(logsDir, "access.fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("mkfifo %s: %v", fifo, err)
		}
		if s.logPathAllowed(fifo) {
			t.Fatalf("a FIFO should be refused")
		}
	}

	// A symlink inside the whitelist must not escape it.
	outside := filepath.Join(t.TempDir(), "secret.log")
	writeTestFile(t, outside, "secret\n", 0o644)
	escape := filepath.Join(logsDir, "escape.log")
	symlinkTestFile(t, outside, escape)
	if s.logPathAllowed(escape) {
		t.Fatalf("a symlink escaping the log directories should be refused")
	}
	// A symlink to a regular file inside the whitelist is allowed.
	insideTarget := filepath.Join(logsDir, "target.log")
	writeTestFile(t, insideTarget, "target\n", 0o644)
	insideLink := filepath.Join(logsDir, "inside.log")
	symlinkTestFile(t, insideTarget, insideLink)
	if !s.logPathAllowed(insideLink) {
		t.Fatalf("a symlink to a whitelisted regular file should be allowed")
	}

	// A configured LogDirWhiteList directory is allowed.
	extraDir := t.TempDir()
	extraLog := filepath.Join(extraDir, "custom.log")
	writeTestFile(t, extraLog, "custom\n", 0o644)
	s.cfg.NginxLogDirWhiteList = []string{extraDir}
	if !s.logPathAllowed(extraLog) {
		t.Fatalf("a file in a LogDirWhiteList directory should be allowed")
	}
	// Relative whitelist entries are ignored.
	s.cfg.NginxLogDirWhiteList = []string{"relative/logs"}
	if s.logPathAllowed(filepath.Join("relative", "logs", "custom.log")) {
		t.Fatalf("a relative log path should be refused")
	}

	if s.logPathAllowed("relative.log") {
		t.Fatalf("relative log path should be refused")
	}
	if s.logPathAllowed("") {
		t.Fatalf("empty log path should be refused")
	}
	if s.logPathAllowed(filepath.Join(logsDir, "missing.log") + string([]byte{0})) {
		t.Fatalf("a path containing NUL should be refused")
	}
}

func TestAgentVersionPrecedence(t *testing.T) {
	original := agentVersionValue
	t.Cleanup(func() { agentVersionValue = original })

	agentVersionValue = "stamped-version"
	t.Setenv("NGINX_UI_AGENT_VERSION", "")
	if got := agentVersion(); got != "stamped-version" {
		t.Fatalf("agentVersion() = %q, want stamped-version", got)
	}
	t.Setenv("NGINX_UI_AGENT_VERSION", "env-version")
	if got := agentVersion(); got != "env-version" {
		t.Fatalf("agentVersion() = %q, want env-version", got)
	}
}

func TestRoutesRegisterAgentEndpoints(t *testing.T) {
	s := newRoutedTestServer(t)
	handler := s.routes()

	request := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(legacySecretHeader, "test-node-secret")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	if recorder := request(http.MethodGet, "/api/agent/info"); recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/info = %d", recorder.Code)
	}
	if recorder := request(http.MethodGet, "/api/agent/sites"); recorder.Code != http.StatusInternalServerError {
		// No sites-available directory in the temp confDir: the route is
		// reached and reports the read failure.
		t.Fatalf("GET /api/agent/sites = %d", recorder.Code)
	}
	if recorder := request(http.MethodPost, "/api/agent/files/apply"); recorder.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/agent/files/apply = %d", recorder.Code)
	}
	if recorder := request(http.MethodGet, "/api/analytic/init"); recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/analytic/init = %d", recorder.Code)
	}

	// Missing credentials are rejected.
	req := httptest.NewRequest(http.MethodGet, "/api/agent/info", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated info = %d", recorder.Code)
	}

	// A wrong method is rejected; the "/" catch-all turns it into a 404.
	req = httptest.NewRequest(http.MethodPost, "/api/agent/info", nil)
	req.Header.Set(legacySecretHeader, "test-node-secret")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusNotFound && recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/agent/info = %d", recorder.Code)
	}
}

func TestMissingServiceCommandWarning(t *testing.T) {
	s, _ := newTestServer(t)
	var buffer strings.Builder
	logger := newTestLogger(&buffer)
	// Cannot create /etc/init.d/nginx in a unit test; when it does exist, the
	// warning must name the missing keys. Assert the helper's decision logic
	// through its output when the file is present.
	if _, err := os.Stat("/etc/init.d/nginx"); err != nil {
		t.Skip("/etc/init.d/nginx is not present on this host")
	}
	s.cfg.NginxReloadCmd = ""
	s.cfg.NginxRestartCmd = ""
	warnMissingServiceCommands(logger, s.cfg)
	output := buffer.String()
	if !strings.Contains(output, "WARNING") || !strings.Contains(output, "ReloadCmd") ||
		!strings.Contains(output, "RestartCmd") {
		t.Fatalf("warning output = %q", output)
	}
}
