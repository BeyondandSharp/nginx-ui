package coremodules

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/stretchr/testify/require"
)

// daemonFixtureSource is a minimal daemon artifact used by the runtime tests.
// It serves the daemon contract: it listens on NGINX_UI_MODULE_SOCKET, answers
// POST /action with a JSON echo of the request plus the environment the host
// exported, answers GET /healthz, and exits cleanly on SIGTERM.
const daemonFixtureSource = `package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func main() {
	socket := os.Getenv("NGINX_UI_MODULE_SOCKET")
	if socket == "" {
		fmt.Fprintln(os.Stderr, "missing NGINX_UI_MODULE_SOCKET")
		os.Exit(2)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	defer func() { _ = os.Remove(socket) }()
	mux := http.NewServeMux()
	mux.HandleFunc("/action", handleAction)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"ok\":true}"))
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	// Record the pid so a test can confirm the process was reaped.
	if dir := os.Getenv("NGINX_UI_MODULE_DATA_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	<-signals
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	_ = os.Remove(socket)
}

func handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var input map[string]any
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	action, _ := input["action"].(string)
	answer := map[string]any{
		"ok":            true,
		"action":        action,
		"params":        input["params"],
		"daemon":        os.Getenv("NGINX_UI_MODULE_DAEMON"),
		"name":          os.Getenv("NGINX_UI_MODULE_NAME"),
		"version":       os.Getenv("NGINX_UI_MODULE_VERSION"),
		"data_dir":      os.Getenv("NGINX_UI_MODULE_DATA_DIR"),
		"storage_token": os.Getenv("NGINX_UI_MODULE_STORAGE_TOKEN"),
		"setting":       os.Getenv("NGINX_UI_SETTING_MODE"),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}
`

var (
	daemonFixtureOnce sync.Once
	daemonFixturePath string
	daemonFixtureErr  error
)

// daemonArtifact compiles the fixture once per test package and returns the
// binary. It mirrors the artifact fixtures: the executable is built outside the
// package so the host installs it exactly like a signed artifact.
func daemonArtifact(t *testing.T) []byte {
	t.Helper()
	daemonFixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "nginx-ui-daemon-fixture-")
		if err != nil {
			daemonFixtureErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(daemonFixtureSource), 0o600); err != nil {
			daemonFixtureErr = err
			return
		}
		// A private module keeps the fixture independent of the repository
		// build tags and of any workspace the test process inherited.
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module daemonfixture\n\ngo 1.27.3\n"), 0o600); err != nil {
			daemonFixtureErr = err
			return
		}
		binary := filepath.Join(dir, "daemon")
		cmd := exec.Command("go", "build", "-o", binary, ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0", "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			daemonFixtureErr = errors.New("build daemon fixture: " + err.Error() + ": " + string(out))
			return
		}
		daemonFixturePath = binary
	})
	require.NoError(t, daemonFixtureErr)
	artifact, err := os.ReadFile(daemonFixturePath)
	require.NoError(t, err)
	return artifact
}

func daemonManifestForTest(name, version string, artifact []byte) agentapi.ModuleManifest {
	sum := sha256.Sum256(artifact)
	return agentapi.ModuleManifest{
		Name: name, Version: version, APIVersion: "action.v1",
		Entry: "daemon", SHA256: hex.EncodeToString(sum[:]), Runtime: "daemon",
		Permissions: []string{"action", "http"},
	}
}

func newDaemonHost(t *testing.T, cfg Config) *Host {
	t.Helper()
	if cfg.Root == "" {
		cfg.Root = t.TempDir()
	}
	host, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = host.Close() })
	return host
}

// runningDaemon returns the live daemon record. The test package shares the
// host internals on purpose: the assertions below need the process handle to
// prove it was reaped and replaced.
func runningDaemon(t *testing.T, host *Host, name string) *daemon {
	t.Helper()
	host.daemonMu.Lock()
	item := host.daemons[name]
	host.daemonMu.Unlock()
	require.NotNil(t, item, "daemon %q is not registered", name)
	return item
}

func requireStopped(t *testing.T, item *daemon) {
	t.Helper()
	select {
	case <-item.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("daemon %q did not stop", item.name)
	}
	require.NotNil(t, item.cmd.ProcessState)
	require.True(t, item.cmd.ProcessState.Exited())
}

func TestDaemonInstallStartsAndServesActions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{
		Root: t.TempDir(),
		ExtraEnv: func(agentapi.ModuleManifest) (map[string]string, error) {
			return map[string]string{"NGINX_UI_MODULE_STORAGE_TOKEN": "token"}, nil
		},
	})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	manifest.Settings = []agentapi.ModuleSetting{
		{Key: "mode", Title: "Mode", Type: "string", Default: "safe"},
	}
	state, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	require.Equal(t, "healthy", state.Health, "install starts an enabled daemon")

	item := runningDaemon(t, host, "demo")
	require.Contains(t, item.socket, string(filepath.Separator)+"demo-1.0.0-")
	require.True(t, strings.HasSuffix(item.socket, ".sock"))
	info, err := os.Stat(item.socket)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSocket, "daemon socket is a unix socket")

	out, err := host.RunAction(context.Background(), "demo", "ping", map[string]any{"x": "y"})
	require.NoError(t, err)
	var answer map[string]any
	require.NoError(t, json.Unmarshal(out, &answer))
	require.Equal(t, true, answer["ok"])
	require.Equal(t, "ping", answer["action"])
	require.Equal(t, "1", answer["daemon"], "the host marks the runtime")
	require.Equal(t, "demo", answer["name"])
	require.Equal(t, "1.0.0", answer["version"])
	require.Equal(t, "token", answer["storage_token"], "storage grants reach the daemon")
	require.Equal(t, "safe", answer["setting"], "settings reach the daemon")
	params, ok := answer["params"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "y", params["x"])

	require.Equal(t, "healthy", host.Health("demo"))
	status, ok := host.Status("demo")
	require.True(t, ok)
	require.Equal(t, "healthy", status.Health)
	states := host.List()
	require.Len(t, states, 1)
	require.Equal(t, "healthy", states[0].Health)

	// A daemon response is one complete body, so streaming must fail clearly
	// instead of silently buffering a stream.
	_, err = host.RunActionStream(context.Background(), "demo", "http_stream", nil, nil, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not support streaming actions")
}

func TestDaemonInvokeHTTPCarriesRequestParams(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)

	out, err := host.InvokeHTTP(context.Background(), "demo", "POST", "/api/demo", "a=1&b=2", []byte("hello"))
	require.NoError(t, err)
	var answer struct {
		Action string         `json:"action"`
		Params map[string]any `json:"params"`
	}
	require.NoError(t, json.Unmarshal(out, &answer), "the raw daemon body is returned")
	require.Equal(t, "http", answer.Action)
	require.Equal(t, "POST", answer.Params["method"])
	require.Equal(t, "/api/demo", answer.Params["path"])
	require.Equal(t, "a=1&b=2", answer.Params["query"])
	require.Equal(t, "hello", answer.Params["body"])
}

func TestDaemonDisableStopsAndRemovesSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	item := runningDaemon(t, host, "demo")
	socket := item.socket

	require.NoError(t, host.SetEnabled("demo", false))
	requireStopped(t, item)
	_, err = os.Stat(socket)
	require.True(t, os.IsNotExist(err), "disable removes the socket")
	require.Equal(t, "disabled", host.Health("demo"))
	_, err = host.RunAction(context.Background(), "demo", "ping", nil)
	require.ErrorIs(t, err, ErrNotEnabled)
}

func TestDaemonReenableRestarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	first := runningDaemon(t, host, "demo")
	firstPID := first.cmd.Process.Pid

	require.NoError(t, host.SetEnabled("demo", false))
	requireStopped(t, first)
	require.NoError(t, host.SetEnabled("demo", true))

	second := runningDaemon(t, host, "demo")
	require.NotSame(t, first, second, "re-enable starts a fresh process")
	require.NotEqual(t, firstPID, second.cmd.Process.Pid)
	require.Equal(t, "healthy", host.Health("demo"))
	out, err := host.RunAction(context.Background(), "demo", "again", nil)
	require.NoError(t, err)
	require.Contains(t, string(out), `"action":"again"`)
}

func TestDaemonUninstallStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	item := runningDaemon(t, host, "demo")
	socket := item.socket

	removed, err := host.Uninstall("demo", false)
	require.NoError(t, err)
	require.Equal(t, []string{"demo"}, removed)
	requireStopped(t, item)
	_, err = os.Stat(socket)
	require.True(t, os.IsNotExist(err), "uninstall removes the socket")
	require.Equal(t, "missing", host.Health("demo"))
}

func TestDaemonHostCloseStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	item := runningDaemon(t, host, "demo")
	socket := item.socket

	require.NoError(t, host.Close())
	requireStopped(t, item)
	_, err = os.Stat(socket)
	require.True(t, os.IsNotExist(err), "Close removes the socket")
	require.Equal(t, "daemon-stopped", host.Health("demo"))
	require.NoError(t, host.Close(), "Close is idempotent")
}

func TestDaemonStartsWhenHostLoadsPersistedState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	root := t.TempDir()
	first, err := New(Config{Root: root})
	require.NoError(t, err)
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	_, err = first.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	require.NoError(t, first.Close())

	reloaded, err := New(Config{Root: root})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reloaded.Close() })
	require.Equal(t, "healthy", reloaded.Health("demo"), "an enabled daemon starts when the host loads")
	out, err := reloaded.RunAction(context.Background(), "demo", "loaded", nil)
	require.NoError(t, err)
	require.Contains(t, string(out), `"action":"loaded"`)
}

func TestDaemonRemovesStaleSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon runtime uses a unix socket")
	}
	artifact := daemonArtifact(t)
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	manifest := daemonManifestForTest("demo", "1.0.0", artifact)
	socket := host.daemonSocketPath(manifest)
	require.NoError(t, os.MkdirAll(filepath.Dir(socket), 0o700))
	// Close a listener without unlinking its path: this is exactly the stale
	// socket a crashed daemon leaves behind.
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	require.NoError(t, err)
	listener.SetUnlinkOnClose(false)
	require.NoError(t, listener.Close())
	_, err = os.Stat(socket)
	require.NoError(t, err, "the stale socket exists before install")

	_, err = host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)
	require.Equal(t, "healthy", host.Health("demo"))
	out, err := host.RunAction(context.Background(), "demo", "ping", nil)
	require.NoError(t, err)
	require.Contains(t, string(out), `"action":"ping"`)
}

func TestDaemonStartFailureIsReported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell daemon test")
	}
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	script := []byte("#!/bin/sh\necho boom >&2\nexit 1\n")
	sum := sha256.Sum256(script)
	manifest := agentapi.ModuleManifest{
		Name: "broken", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "broken.sh", SHA256: hex.EncodeToString(sum[:]), Runtime: "daemon",
	}
	_, err := host.InstallArtifact(context.Background(), manifest, script)
	require.Error(t, err)
	require.Contains(t, err.Error(), "did not become ready")
	require.Contains(t, err.Error(), "boom")
	require.Equal(t, "daemon-stopped", host.Health("broken"))
}

func TestDaemonRuntimeManifestValidation(t *testing.T) {
	artifact := []byte("daemon")
	valid := daemonManifestForTest("demo", "1.0.0", artifact)
	require.NoError(t, validateManifest(valid), "the daemon runtime is part of the contract")

	invalid := valid
	invalid.Runtime = "daemonx"
	err := validateManifest(invalid)
	require.Error(t, err)
	require.Contains(t, err.Error(), `unsupported module runtime "daemonx"`)

	// InstallArtifact validates before it writes the artifact, so a bad
	// runtime never reaches the filesystem.
	host := newDaemonHost(t, Config{Root: t.TempDir()})
	_, err = host.InstallArtifact(context.Background(), invalid, artifact)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported module runtime")

	builtinRuntime := valid
	builtinRuntime.Runtime = "builtin"
	require.ErrorContains(t, validateManifest(builtinRuntime), "requires the builtin flag")
}

func TestDaemonBoundedStderr(t *testing.T) {
	writer := &daemonStderr{sink: io.Discard}
	chunk := bytes.Repeat([]byte("x"), 4<<10)
	for i := 0; i < int(MaxErrorSize/(4<<10))+2; i++ {
		_, err := writer.Write(chunk)
		require.NoError(t, err)
	}
	require.LessOrEqual(t, len(writer.String()), MaxErrorSize)
	require.True(t, strings.HasSuffix(writer.String(), "xxxx"), "the tail of the log is kept")
}
