package coremodules

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// The daemon runtime keeps one artifact process resident for the lifetime of
// the module. The process serves the action protocol as HTTP over a private
// unix socket instead of the stdin/stdout framing the one-shot and worker
// runtimes use, because a long-lived service owns background work and cannot
// spend its stdout on protocol frames.
const (
	// daemonEnv marks the process as a supervised daemon runtime.
	daemonEnv = "NGINX_UI_MODULE_DAEMON"
	// daemonSocketEnv names the unix socket the daemon must serve.
	daemonSocketEnv = "NGINX_UI_MODULE_SOCKET"

	// daemonStopTimeout bounds the graceful SIGTERM wait, and
	// daemonKillTimeout bounds the final reap after SIGKILL.
	daemonStopTimeout = 5 * time.Second
	daemonKillTimeout = 2 * time.Second

	// daemonSocketPathLimit stays below the 108-byte sun_path limit of Linux
	// and the 104-byte limit of macOS, so the path plus its trailing NUL never
	// overflows.
	daemonSocketPathLimit = 100
	// daemonSocketBaseLimit bounds the generated file name so a manifest name
	// and version at their maximum lengths still fit the socket path budget.
	daemonSocketBaseLimit = 72
	// daemonReadyInterval is the poll interval while waiting for the socket.
	daemonReadyInterval = 10 * time.Millisecond
)

// daemon is one supervised daemon process.
type daemon struct {
	name    string
	version string
	socket  string
	cmd     *exec.Cmd
	done    chan struct{}
	// exitErr is written once before done is closed and read only after done
	// is closed, so it needs no additional lock.
	exitErr error
	stderr  *daemonStderr
	client  *http.Client
}

// daemonStderr tees the daemon stderr to the core stderr and keeps the last
// MaxErrorSize bytes for a start or action failure message. It never returns an
// error, so a chatty daemon cannot block on its own log output.
type daemonStderr struct {
	// sink receives the live log. A nil sink means os.Stderr; tests use a
	// discard sink so their output stays readable.
	sink io.Writer
	mu   sync.Mutex
	buf  bytes.Buffer
}

func (w *daemonStderr) Write(p []byte) (int, error) {
	sink := w.sink
	if sink == nil {
		sink = os.Stderr
	}
	_, _ = sink.Write(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.buf.Write(p)
	if w.buf.Len() > MaxErrorSize {
		raw := w.buf.Bytes()
		kept := append([]byte(nil), raw[len(raw)-MaxErrorSize:]...)
		w.buf.Reset()
		_, _ = w.buf.Write(kept)
	}
	return len(p), nil
}

func (w *daemonStderr) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// startDaemons starts every enabled daemon module after the host loaded its
// persisted state. A failure is not fatal: the module stays enabled, Health
// reports daemon-stopped, and the next enable or reinstall retries the start.
func (h *Host) startDaemons() {
	h.mu.Lock()
	type pending struct {
		name     string
		manifest agentapi.ModuleManifest
	}
	items := make([]pending, 0)
	for name, item := range h.modules {
		if item.builtin || !item.installed || !item.enabled || item.manifest.Runtime != "daemon" {
			continue
		}
		items = append(items, pending{name: name, manifest: item.manifest})
	}
	h.mu.Unlock()
	slices.SortFunc(items, func(left, right pending) int {
		return strings.Compare(left.name, right.name)
	})
	for _, item := range items {
		_ = h.startDaemon(item.name, item.manifest)
	}
}

// daemonManifest returns the manifest of an enabled daemon module and whether
// the module uses the daemon runtime.
func (h *Host) daemonManifest(name string) (agentapi.ModuleManifest, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	if !ok || item.builtin || !item.installed || !item.enabled || item.manifest.Runtime != "daemon" {
		return agentapi.ModuleManifest{}, false
	}
	return item.manifest, true
}

// startDaemon launches the daemon of one module and waits until its socket is
// ready. It replaces a previous instance of the same module, which is how an
// upgrade or a re-enable picks up the new entry. The caller must not hold h.mu.
func (h *Host) startDaemon(name string, manifest agentapi.ModuleManifest) error {
	if manifest.Runtime != "daemon" {
		return nil
	}
	entry, err := h.entryPath(manifest)
	if err != nil {
		return err
	}
	h.daemonOpMu.Lock()
	defer h.daemonOpMu.Unlock()
	// Stop the previous instance first so two daemons never share the socket
	// and an upgrade stops the old version before the new one binds.
	_ = h.stopDaemonOpLocked(name)

	socket := h.daemonSocketPath(manifest)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return fmt.Errorf("create module daemon socket directory: %w", err)
	}
	// A crash leaves the socket file behind; unix sockets are not unlinked by
	// the kernel on process exit, so remove the stale path before binding.
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale module daemon socket: %w", err)
	}
	// Reuse the exact environment of request actions, including the storage
	// gateway grants and settings, so the daemon sees the same module contract.
	env := append(h.moduleEnv(manifest), daemonEnv+"=1", daemonSocketEnv+"="+socket)
	cmd := exec.Command(entry)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = append(os.Environ(), env...)
	// A daemon speaks HTTP on the socket, never the stdin/stdout protocol, so
	// it gets no pipes. Its stdout is discarded and stderr is teed to the core
	// stderr and a bounded buffer.
	cmd.Stdout = nil
	log := &daemonStderr{}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start module daemon %q: %w", name, err)
	}
	item := &daemon{
		name: name, version: manifest.Version, socket: socket, cmd: cmd,
		done: make(chan struct{}), stderr: log, client: daemonHTTPClient(socket),
	}
	go func() {
		item.exitErr = cmd.Wait()
		close(item.done)
	}()
	if err := item.waitReady(h.cfg.ExecTimeout); err != nil {
		_ = item.stop()
		return fmt.Errorf("module daemon %q did not become ready: %w: %s", name, err, strings.TrimSpace(log.String()))
	}
	h.daemonMu.Lock()
	h.daemons[name] = item
	h.daemonMu.Unlock()
	return nil
}

// stopDaemon stops one daemon and removes its socket. It is a no-op when the
// module has no running daemon.
func (h *Host) stopDaemon(name string) error {
	h.daemonOpMu.Lock()
	defer h.daemonOpMu.Unlock()
	return h.stopDaemonOpLocked(name)
}

// stopDaemonOpLocked stops one daemon. The caller holds h.daemonOpMu. It never
// holds h.mu, so a slow shutdown cannot block Status, List or RunAction.
func (h *Host) stopDaemonOpLocked(name string) error {
	h.daemonMu.Lock()
	item := h.daemons[name]
	delete(h.daemons, name)
	h.daemonMu.Unlock()
	if item == nil {
		return nil
	}
	return item.stop()
}

// daemonSocketPath returns the socket path of one module version. The path is
// keyed by sanitized name and version, so two installed versions never share a
// socket; a long path falls back to a short directory derived from DataRoot.
func (h *Host) daemonSocketPath(manifest agentapi.ModuleManifest) string {
	name := sanitizeSocketName(manifest.Name)
	version := sanitizeSocketName(manifest.Version)
	// The PID keeps a restart handover safe: the old core can stop its daemon
	// and unlink its socket without touching the socket the new core just
	// bound, and two supervisors never share one path.
	instance := strconv.Itoa(os.Getpid())
	base := name + "-" + version + "-" + instance + ".sock"
	if len(base) > daemonSocketBaseLimit {
		sum := sha256.Sum256([]byte(name + "@" + version + "@" + instance))
		base = truncateSocketName(name, 40) + "-" + hex.EncodeToString(sum[:6]) + ".sock"
	}
	path := filepath.Join(h.cfg.DataRoot, base)
	if len(path) <= daemonSocketPathLimit {
		return path
	}
	// The installation prefix can be deeper than the socket limit, so fall
	// back to a short per-DataRoot runtime directory. The digest keeps two
	// hosts with different data roots apart.
	sum := sha256.Sum256([]byte(h.cfg.DataRoot))
	dir := filepath.Join(os.TempDir(), "nginx-ui-modules-"+hex.EncodeToString(sum[:6]))
	return filepath.Join(dir, base)
}

// sanitizeSocketName turns a manifest name or version into a file name safe
// for a unix socket path. Manifest validation already restricts the value, but
// the daemon contract must not trust a persisted file.
func sanitizeSocketName(value string) string {
	var builder strings.Builder
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z':
			builder.WriteRune(char)
		case char >= 'A' && char <= 'Z':
			builder.WriteRune(char)
		case char >= '0' && char <= '9':
			builder.WriteRune(char)
		case char == '-', char == '.', char == '_':
			builder.WriteRune(char)
		default:
			builder.WriteRune('-')
		}
	}
	name := strings.Trim(builder.String(), ".-_")
	if name == "" {
		return "module"
	}
	return name
}

func truncateSocketName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	return name[:limit]
}

// daemonHTTPClient returns an HTTP client whose transport dials the module
// unix socket. Every request uses a fresh connection bound to the socket path
// of one running instance.
func daemonHTTPClient(socket string) *http.Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	return &http.Client{Transport: transport}
}

// waitReady blocks until the daemon accepts a connection on its socket or the
// timeout expires. A daemon that exits before it binds fails immediately.
func (d *daemon) waitReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-d.done:
			return fmt.Errorf("process exited before the socket was ready: %v", d.exitErr)
		default:
		}
		conn, err := net.DialTimeout("unix", d.socket, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("socket %s not ready: %w", d.socket, err)
		}
		select {
		case <-d.done:
			return fmt.Errorf("process exited before the socket was ready: %v", d.exitErr)
		case <-time.After(daemonReadyInterval):
		}
	}
}

// stop terminates the daemon with SIGTERM, waits for a bounded time and falls
// back to SIGKILL, then reaps the process and removes the socket. It is
// idempotent.
func (d *daemon) stop() error {
	if d.cmd.Process != nil {
		_ = d.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-d.done:
	case <-time.After(daemonStopTimeout):
		if d.cmd.Process != nil {
			_ = d.cmd.Process.Kill()
		}
		select {
		case <-d.done:
		case <-time.After(daemonKillTimeout):
		}
	}
	// The process may have unlinked its own socket on shutdown; remove any
	// leftover path so a later start never binds to a stale file.
	_ = os.Remove(d.socket)
	if d.client != nil {
		d.client.CloseIdleConnections()
	}
	return nil
}

// request posts one action to the daemon and returns the raw response body.
func (d *daemon) request(ctx context.Context, body []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/action", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := d.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("module daemon request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, readErr := io.ReadAll(io.LimitReader(response.Body, MaxOutputSize))
	if readErr != nil {
		return nil, fmt.Errorf("read module daemon response: %w", readErr)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("module daemon action failed: %s: %s", response.Status, strings.TrimSpace(string(answer)))
	}
	return answer, nil
}

// runDaemon executes one action over the unix socket of a running daemon.
func (h *Host) runDaemon(ctx context.Context, name, action string, params map[string]any) ([]byte, error) {
	h.daemonMu.Lock()
	item := h.daemons[name]
	h.daemonMu.Unlock()
	if item == nil {
		return nil, fmt.Errorf("module daemon %q is not running; it restarts on the next enable or reinstall", name)
	}
	select {
	case <-item.done:
		return nil, fmt.Errorf("module daemon %q has stopped; it restarts on the next enable or reinstall", name)
	default:
	}
	request, err := json.Marshal(map[string]any{"action": action, "params": params})
	if err != nil {
		return nil, fmt.Errorf("encode module daemon request: %w", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, h.cfg.ExecTimeout)
	defer cancel()
	return item.request(runCtx, request)
}

// daemonHealthy reports whether a daemon process is alive and still owns its
// socket. It is deliberately cheap: Health runs on every List and Status.
func (h *Host) daemonHealthy(name string) bool {
	h.daemonMu.Lock()
	item := h.daemons[name]
	h.daemonMu.Unlock()
	if item == nil {
		return false
	}
	select {
	case <-item.done:
		return false
	default:
	}
	info, err := os.Stat(item.socket)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSocket != 0
}

// Close stops every daemon and worker this host started. It is safe to call
// more than once and must be used by an owner of the host on shutdown so no
// daemon or worker process is left behind.
func (h *Host) Close() error {
	h.daemonOpMu.Lock()
	h.daemonMu.Lock()
	names := make([]string, 0, len(h.daemons))
	for name := range h.daemons {
		names = append(names, name)
	}
	h.daemonMu.Unlock()
	var firstErr error
	for _, name := range names {
		if err := h.stopDaemonOpLocked(name); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	h.daemonOpMu.Unlock()

	h.workerMu.Lock()
	workers := make([]string, 0, len(h.workers))
	for name := range h.workers {
		workers = append(workers, name)
	}
	h.workerMu.Unlock()
	for _, name := range workers {
		h.stopWorkerLocked(name)
	}
	return firstErr
}
