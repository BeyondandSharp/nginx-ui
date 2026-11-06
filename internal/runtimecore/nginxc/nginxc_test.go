package nginxc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// nonexistentPID is above the Linux pid_max limit, so it is reliably not a
// live process on any supported host.
const nonexistentPID = 1<<31 - 2

const defaultFakeVersionOutput = `nginx version: nginx/1.25.4
built by gcc 12.2.0
configure arguments: --prefix=/etc/nginx --conf-path=/etc/nginx/nginx.conf --pid-path=/run/nginx.pid --http-log-path=/var/log/nginx/access.log --error-log-path=/var/log/nginx/error.log`

// fakeNginxOptions configures the generated fake nginx shell script.
type fakeNginxOptions struct {
	versionOutput string
	testExit      int
	reloadExit    int
	stopExit      int
	// stopRemovesPID, when set, makes a `-s stop` invocation delete that PID
	// file, simulating a process that exits without signalling the test.
	stopRemovesPID string
	// startSleepSeconds delays a direct start so concurrency can be observed.
	startSleepSeconds int
}

// fakeNginx is an executable shell script that records its invocations.
type fakeNginx struct {
	path    string
	logPath string
}

// calls returns the recorded invocation log.
func (f *fakeNginx) calls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		t.Fatalf("read fake nginx log: %v", err)
	}
	return string(data)
}

const fakeNginxScript = `#!/bin/sh
LOG=__LOG__
printf 'CALL' >> "$LOG"
for arg in "$@"; do printf ' %s' "$arg" >> "$LOG"; done
printf '\n' >> "$LOG"
case "$1" in
-V)
cat <<'NGINX_VERSION_EOF'
__VERSION__
NGINX_VERSION_EOF
exit 0
;;
-t)
echo "fake nginx: configuration file test"
exit __TEST_EXIT__
;;
-s)
if [ "$2" = "reload" ]; then
echo "fake nginx: reload"
exit __RELOAD_EXIT__
fi
if [ "$2" = "stop" ]; then
echo "fake nginx: stop"
__STOP_ACTION__
exit __STOP_EXIT__
fi
;;
esac
__START_ACTION__
echo "fake nginx: started"
exit 0
`

// newFakeNginx writes a fake nginx script into a temporary directory. It
// requires a POSIX shell and is skipped on Windows.
func newFakeNginx(t *testing.T, options fakeNginxOptions) *fakeNginx {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake nginx shell script requires a POSIX shell")
	}

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "nginx")
	logPath := filepath.Join(dir, "calls.log")

	version := options.versionOutput
	if version == "" {
		version = defaultFakeVersionOutput
	}
	if !strings.HasSuffix(version, "\n") {
		version += "\n"
	}

	stopAction := ":"
	if options.stopRemovesPID != "" {
		stopAction = "rm -f " + shellQuote(options.stopRemovesPID)
	}
	startAction := ":"
	if options.startSleepSeconds > 0 {
		startAction = "sleep " + strconv.Itoa(options.startSleepSeconds)
	}

	script := strings.NewReplacer(
		"__LOG__", shellQuote(logPath),
		"__VERSION__", version,
		"__TEST_EXIT__", strconv.Itoa(options.testExit),
		"__RELOAD_EXIT__", strconv.Itoa(options.reloadExit),
		"__STOP_EXIT__", strconv.Itoa(options.stopExit),
		"__STOP_ACTION__", stopAction,
		"__START_ACTION__", startAction,
	).Replace(fakeNginxScript)

	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake nginx: %v", err)
	}

	return &fakeNginx{path: scriptPath, logPath: logPath}
}

// shellQuote quotes value for a POSIX shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// writePIDFile writes a PID file containing pid.
func writePIDFile(t *testing.T, path string, pid int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o644); err != nil {
		t.Fatalf("write PID file: %v", err)
	}
}

// waitForOperation polls until the operation is no longer running.
func waitForOperation(t *testing.T, c *Controller, id string, timeout time.Duration) Operation {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		operation, ok := c.Operation(id)
		if !ok {
			t.Fatalf("operation %q not found", id)
		}
		if operation.State != OperationRunning {
			return operation
		}
		if time.Now().After(deadline) {
			t.Fatalf("operation %q did not finish within %s", id, timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// assertStringContains fails when value does not contain want.
func assertStringContains(t *testing.T, value, want string) {
	t.Helper()
	if !strings.Contains(value, want) {
		t.Fatalf("expected %q to contain %q", value, want)
	}
}

// assertStringNotContains fails when value contains unwanted.
func assertStringNotContains(t *testing.T, value, unwanted string) {
	t.Helper()
	if strings.Contains(value, unwanted) {
		t.Fatalf("expected %q not to contain %q", value, unwanted)
	}
}

func TestInfoDiscoveryFromVersionOutput(t *testing.T) {
	versionOutput := `nginx version: nginx/1.25.4
built by gcc 12.2.0
configure arguments: --prefix=/opt/nginx --conf-path=/opt/nginx/conf/nginx.conf --pid-path=/run/nginx.pid --http-log-path=/var/log/nginx/access.log --error-log-path=/var/log/nginx/error.log --with-http_ssl_module --with-http_v2_module --with-stream=dynamic --add-module=/build/ngx_brotli-1.0.0 --add-dynamic-module=/build/ngx_http_geoip2_module`
	fake := newFakeNginx(t, fakeNginxOptions{versionOutput: versionOutput})
	c := New(Config{SbinPath: fake.path})

	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatalf("Info returned error: %v", err)
	}

	if info.SbinPath != fake.path {
		t.Errorf("SbinPath = %q, want %q", info.SbinPath, fake.path)
	}
	if info.ConfigDir != "/opt/nginx/conf" {
		t.Errorf("ConfigDir = %q, want %q", info.ConfigDir, "/opt/nginx/conf")
	}
	if info.ConfigPath != "/opt/nginx/conf/nginx.conf" {
		t.Errorf("ConfigPath = %q, want %q", info.ConfigPath, "/opt/nginx/conf/nginx.conf")
	}
	if info.PIDPath != "/run/nginx.pid" {
		t.Errorf("PIDPath = %q, want %q", info.PIDPath, "/run/nginx.pid")
	}
	if info.AccessLogPath != "/var/log/nginx/access.log" {
		t.Errorf("AccessLogPath = %q, want %q", info.AccessLogPath, "/var/log/nginx/access.log")
	}
	if info.ErrorLogPath != "/var/log/nginx/error.log" {
		t.Errorf("ErrorLogPath = %q, want %q", info.ErrorLogPath, "/var/log/nginx/error.log")
	}
	if info.Version != "1.25.4" {
		t.Errorf("Version = %q, want %q", info.Version, "1.25.4")
	}

	wantModules := "http_ssl,http_v2,stream,ngx_brotli,ngx_http_geoip2_module"
	if got := strings.Join(info.Modules, ","); got != wantModules {
		t.Errorf("Modules = %q, want %q", got, wantModules)
	}

	// A second call must use the cached discovery output.
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatalf("second Info returned error: %v", err)
	}
	versionCalls := strings.Count(fake.calls(t), "CALL -V")
	if versionCalls != 1 {
		t.Errorf("nginx -V was called %d times, want 1", versionCalls)
	}
}

func TestInfoFallsBackWhenVersionFails(t *testing.T) {
	c := New(Config{SbinPath: filepath.Join(t.TempDir(), "missing-nginx")})

	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatalf("Info returned error: %v", err)
	}
	if info.ConfigDir != "/etc/nginx" {
		t.Errorf("ConfigDir = %q, want /etc/nginx", info.ConfigDir)
	}
	if info.ConfigPath != "/etc/nginx/nginx.conf" {
		t.Errorf("ConfigPath = %q, want /etc/nginx/nginx.conf", info.ConfigPath)
	}
	if info.PIDPath != "/etc/nginx/nginx.pid" {
		t.Errorf("PIDPath = %q, want /etc/nginx/nginx.pid", info.PIDPath)
	}
	if info.AccessLogPath != "/var/log/nginx/access.log" {
		t.Errorf("AccessLogPath = %q, want /var/log/nginx/access.log", info.AccessLogPath)
	}
	if info.ErrorLogPath != "/var/log/nginx/error.log" {
		t.Errorf("ErrorLogPath = %q, want /var/log/nginx/error.log", info.ErrorLogPath)
	}
	if info.Version != "" {
		t.Errorf("Version = %q, want empty when nginx -V fails", info.Version)
	}
	if info.Modules != nil {
		t.Errorf("Modules = %v, want nil when nginx -V fails", info.Modules)
	}
}

func TestLayoutDerivesFromConfigDir(t *testing.T) {
	c := New(Config{
		ConfigDir:       "/etc/nginx",
		CertDirs:        []string{"/etc/certs", "/opt/certs"},
		SitesEnabledDir: "/custom/sites-enabled",
	})
	layout := c.Layout()

	if layout.ConfigDir != "/etc/nginx" {
		t.Errorf("ConfigDir = %q, want /etc/nginx", layout.ConfigDir)
	}
	checks := map[string]string{
		"SitesAvailableDir":   "/etc/nginx/sites-available",
		"SitesEnabledDir":     "/custom/sites-enabled",
		"StreamsAvailableDir": "/etc/nginx/streams-available",
		"StreamsEnabledDir":   "/etc/nginx/streams-enabled",
		"MaintenanceDir":      "/etc/nginx/maintenance",
	}
	got := map[string]string{
		"SitesAvailableDir":   layout.SitesAvailableDir,
		"SitesEnabledDir":     layout.SitesEnabledDir,
		"StreamsAvailableDir": layout.StreamsAvailableDir,
		"StreamsEnabledDir":   layout.StreamsEnabledDir,
		"MaintenanceDir":      layout.MaintenanceDir,
	}
	for field, want := range checks {
		if got[field] != want {
			t.Errorf("%s = %q, want %q", field, got[field], want)
		}
	}
	if strings.Join(layout.CertDirs, ",") != "/etc/certs,/opt/certs" {
		t.Errorf("CertDirs = %v, want [/etc/certs /opt/certs]", layout.CertDirs)
	}
	if strings.Join(layout.LogDirs, ",") != "/etc/nginx/logs" {
		t.Errorf("LogDirs = %v, want [/etc/nginx/logs]", layout.LogDirs)
	}

	// Explicit slices are copied so callers cannot mutate controller state.
	layout.CertDirs[0] = "/mutated"
	again := c.Layout()
	if again.CertDirs[0] != "/etc/certs" {
		t.Errorf("Layout did not return a copy of CertDirs: %v", again.CertDirs)
	}
}

func TestTestSuccessAndFailure(t *testing.T) {
	tests := []struct {
		name      string
		exitCode  int
		wantOK    bool
		wantLevel string
	}{
		{name: "success", exitCode: 0, wantOK: true, wantLevel: LevelSuccess},
		{name: "failure", exitCode: 1, wantOK: false, wantLevel: LevelError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeNginx(t, fakeNginxOptions{testExit: test.exitCode})
			c := New(Config{SbinPath: fake.path, ConfigDir: t.TempDir()})

			result, err := c.Test(context.Background())
			if err != nil {
				t.Fatalf("Test returned error for nginx exit %d: %v", test.exitCode, err)
			}
			if result.OK != test.wantOK {
				t.Errorf("OK = %v, want %v", result.OK, test.wantOK)
			}
			if result.Level != test.wantLevel {
				t.Errorf("Level = %q, want %q", result.Level, test.wantLevel)
			}
			if result.ExitCode != test.exitCode {
				t.Errorf("ExitCode = %d, want %d", result.ExitCode, test.exitCode)
			}
			assertStringContains(t, result.Output, "fake nginx: configuration file test")
			assertStringContains(t, fake.calls(t), "CALL -t")
		})
	}

	t.Run("execution failure", func(t *testing.T) {
		c := New(Config{SbinPath: filepath.Join(t.TempDir(), "missing-nginx")})
		if _, err := c.Test(context.Background()); err == nil {
			t.Fatal("Test returned a nil error for a missing nginx executable")
		}
	})
}

func TestReloadStartsWhenNotRunning(t *testing.T) {
	fake := newFakeNginx(t, fakeNginxOptions{})
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "nginx.pid")
	configPath := filepath.Join(dir, "nginx.conf")
	writePIDFile(t, pidPath, nonexistentPID)

	c := New(Config{
		SbinPath:   fake.path,
		ConfigDir:  dir,
		ConfigPath: configPath,
		PIDPath:    pidPath,
	})

	result, err := c.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload returned error: %v", err)
	}
	if !result.OK {
		t.Fatalf("Reload failed: %+v", result)
	}

	calls := fake.calls(t)
	assertStringContains(t, calls, "CALL -c "+configPath)
	assertStringNotContains(t, calls, "-s reload")
}

func TestReloadRunningSendsReloadSignal(t *testing.T) {
	fake := newFakeNginx(t, fakeNginxOptions{reloadExit: 0})
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "nginx.pid")
	writePIDFile(t, pidPath, os.Getpid())

	c := New(Config{SbinPath: fake.path, ConfigDir: dir, PIDPath: pidPath})

	result, err := c.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload returned error: %v", err)
	}
	if !result.OK {
		t.Fatalf("Reload failed: %+v", result)
	}
	assertStringContains(t, fake.calls(t), "CALL -s reload")
}

func TestIsRunning(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing PID file", func(t *testing.T) {
		c := New(Config{ConfigDir: dir, PIDPath: filepath.Join(dir, "missing.pid")})
		running, pid, err := c.IsRunning(context.Background())
		if err != nil {
			t.Fatalf("IsRunning returned error: %v", err)
		}
		if running || pid != 0 {
			t.Fatalf("IsRunning = (%v, %d), want (false, 0)", running, pid)
		}
	})

	t.Run("current process", func(t *testing.T) {
		pidPath := filepath.Join(dir, "current.pid")
		writePIDFile(t, pidPath, os.Getpid())
		c := New(Config{ConfigDir: dir, PIDPath: pidPath})

		running, pid, err := c.IsRunning(context.Background())
		if err != nil {
			t.Fatalf("IsRunning returned error: %v", err)
		}
		if !running {
			t.Fatal("IsRunning reported the current process as not running")
		}
		if pid != os.Getpid() {
			t.Fatalf("pid = %d, want %d", pid, os.Getpid())
		}
	})

	t.Run("stale PID file", func(t *testing.T) {
		pidPath := filepath.Join(dir, "stale.pid")
		writePIDFile(t, pidPath, nonexistentPID)
		c := New(Config{ConfigDir: dir, PIDPath: pidPath})

		running, pid, err := c.IsRunning(context.Background())
		if err != nil {
			t.Fatalf("IsRunning returned error: %v", err)
		}
		if running || pid != 0 {
			t.Fatalf("IsRunning = (%v, %d), want (false, 0) for a stale PID file", running, pid)
		}
	})

	t.Run("empty PID file", func(t *testing.T) {
		pidPath := filepath.Join(dir, "empty.pid")
		if err := os.WriteFile(pidPath, nil, 0o644); err != nil {
			t.Fatalf("write empty PID file: %v", err)
		}
		c := New(Config{ConfigDir: dir, PIDPath: pidPath})

		running, pid, err := c.IsRunning(context.Background())
		if err != nil {
			t.Fatalf("IsRunning returned error: %v", err)
		}
		if running || pid != 0 {
			t.Fatalf("IsRunning = (%v, %d), want (false, 0) for an empty PID file", running, pid)
		}
	})
}

func TestRestartNotRunningStartsFakeNginx(t *testing.T) {
	fake := newFakeNginx(t, fakeNginxOptions{})
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "nginx.pid")
	configPath := filepath.Join(dir, "nginx.conf")
	writePIDFile(t, pidPath, nonexistentPID)

	c := New(Config{
		SbinPath:   fake.path,
		ConfigDir:  dir,
		ConfigPath: configPath,
		PIDPath:    pidPath,
	})

	id, err := c.Restart(context.Background())
	if err != nil {
		t.Fatalf("Restart returned error: %v", err)
	}
	operation := waitForOperation(t, c, id, 5*time.Second)

	if operation.State != OperationSucceeded {
		t.Fatalf("State = %q, want %q (message: %s)", operation.State, OperationSucceeded, operation.Message)
	}
	if operation.FinishedAt == nil {
		t.Fatal("FinishedAt is nil after the operation completed")
	}
	if operation.ExitCode == nil || *operation.ExitCode != 0 {
		t.Fatalf("ExitCode = %v, want 0", operation.ExitCode)
	}
	if operation.Action != "restart" {
		t.Errorf("Action = %q, want restart", operation.Action)
	}
	assertStringContains(t, fake.calls(t), "CALL -c "+configPath)
}

func TestRestartExecutionFailureIsRecorded(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "nginx.pid")
	writePIDFile(t, pidPath, nonexistentPID)

	c := New(Config{
		SbinPath:  filepath.Join(dir, "missing-nginx"),
		ConfigDir: dir,
		PIDPath:   pidPath,
	})

	id, err := c.Restart(context.Background())
	if err != nil {
		t.Fatalf("Restart returned error: %v", err)
	}
	operation := waitForOperation(t, c, id, 5*time.Second)

	if operation.State != OperationFailed {
		t.Fatalf("State = %q, want %q (message: %s)", operation.State, OperationFailed, operation.Message)
	}
	if operation.FinishedAt == nil {
		t.Fatal("FinishedAt is nil after the failed operation completed")
	}
	if operation.Message == "" {
		t.Fatal("Message is empty after a failed restart")
	}
	if operation.ExitCode != nil {
		t.Errorf("ExitCode = %v, want nil when the binary could not be executed", operation.ExitCode)
	}
}

func TestRestartSignalStopDoesNotKillTestProcess(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "nginx.pid")
	configPath := filepath.Join(dir, "nginx.conf")
	// Point the PID file at the test process. The fake stop handler removes
	// the PID file instead of signalling anything, so the test process is
	// never touched.
	writePIDFile(t, pidPath, os.Getpid())

	fake := newFakeNginx(t, fakeNginxOptions{
		stopRemovesPID: pidPath,
	})
	c := New(Config{
		SbinPath:        fake.path,
		ConfigDir:       dir,
		ConfigPath:      configPath,
		PIDPath:         pidPath,
		RestartStrategy: RestartStrategySignal,
	})

	id, err := c.Restart(context.Background())
	if err != nil {
		t.Fatalf("Restart returned error: %v", err)
	}
	operation := waitForOperation(t, c, id, 5*time.Second)

	if operation.State != OperationSucceeded {
		t.Fatalf("State = %q, want %q (message: %s)", operation.State, OperationSucceeded, operation.Message)
	}
	if operation.ExitCode == nil || *operation.ExitCode != 0 {
		t.Fatalf("ExitCode = %v, want 0", operation.ExitCode)
	}

	calls := fake.calls(t)
	assertStringContains(t, calls, "CALL -s stop")
	assertStringContains(t, calls, "CALL -c "+configPath)
	if _, statErr := os.Stat(pidPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("PID file still exists after the simulated stop: %v", statErr)
	}
}

func TestRestartConcurrentAndOperationLookup(t *testing.T) {
	if _, ok := New(Config{ConfigDir: t.TempDir()}).Operation("unknown"); ok {
		t.Fatal("Operation returned ok for an unknown id")
	}

	dir := t.TempDir()
	fake := newFakeNginx(t, fakeNginxOptions{startSleepSeconds: 1})
	pidPath := filepath.Join(dir, "nginx.pid")
	writePIDFile(t, pidPath, nonexistentPID)

	c := New(Config{
		SbinPath:        fake.path,
		ConfigDir:       dir,
		PIDPath:         pidPath,
		RestartStrategy: RestartStrategySignal,
	})

	firstID, err := c.Restart(context.Background())
	if err != nil {
		t.Fatalf("first Restart returned error: %v", err)
	}

	if _, err := c.Restart(context.Background()); !errors.Is(err, ErrOperationRunning) {
		t.Fatalf("second Restart error = %v, want %v", err, ErrOperationRunning)
	}

	operation := waitForOperation(t, c, firstID, 5*time.Second)
	if operation.State != OperationSucceeded {
		t.Fatalf("State = %q, want %q (message: %s)", operation.State, OperationSucceeded, operation.Message)
	}

	if _, ok := c.Operation(firstID); !ok {
		t.Fatal("Operation did not find the completed restart")
	}
}
