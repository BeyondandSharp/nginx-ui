// Package localmodules hosts controller-local plugins. A plugin is a signed
// artifact contract in the agent sense, but runs on the controller for the
// local node. HTTP routes are served through /api/plugins/<name>/proxy/*.
package localmodules

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type state struct {
	Plugins map[string]agentapi.ModuleManifest `json:"plugins"`
	Enabled map[string]bool                    `json:"enabled,omitempty"`
}

type Plugin struct {
	Manifest agentapi.ModuleManifest `json:"manifest"`
	Enabled  bool                    `json:"enabled"`
}

type Host struct {
	root       string
	statePath  string
	mu         sync.Mutex
	plugins    map[string]*Plugin
	workerMu   sync.Mutex
	workers    map[string][]*worker
	workerNext map[string]uint64
}

type worker struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	mu     sync.Mutex
}

func New(root string) (*Host, error) {
	if root == "" {
		root = "/etc/nginx-ui/plugins"
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	h := &Host{root: root, statePath: filepath.Join(root, "state.json"), plugins: map[string]*Plugin{}, workers: map[string][]*worker{}, workerNext: map[string]uint64{}}
	data, err := os.ReadFile(h.statePath)
	if err == nil {
		var saved state
		if json.Unmarshal(data, &saved) == nil {
			for name, manifest := range saved.Plugins {
				enabled := true
				if value, ok := saved.Enabled[name]; ok {
					enabled = value
				}
				h.plugins[name] = &Plugin{Manifest: manifest, Enabled: enabled}
			}
		}
	}
	return h, nil
}

func (h *Host) List() []Plugin {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Plugin, 0, len(h.plugins))
	for _, plugin := range h.plugins {
		out = append(out, *plugin)
	}
	return out
}

func (h *Host) Install(manifest agentapi.ModuleManifest, artifact []byte) (*Plugin, error) {
	if !namePattern.MatchString(manifest.Name) || manifest.Version == "" || manifest.Entry == "" {
		return nil, errors.New("invalid plugin manifest")
	}
	sum := sha256.Sum256(artifact)
	if manifest.SHA256 != "" && !strings.EqualFold(manifest.SHA256, hex.EncodeToString(sum[:])) {
		return nil, errors.New("plugin artifact checksum mismatch")
	}
	dir := filepath.Join(h.root, manifest.Name, manifest.Version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	entry := filepath.Join(dir, filepath.Base(manifest.Entry))
	if err := os.WriteFile(entry, artifact, 0o700); err != nil {
		return nil, err
	}
	manifestRaw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, ".manifest.json"), manifestRaw, 0o600); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plugins[manifest.Name] = &Plugin{Manifest: manifest, Enabled: true}
	if err := h.persistLocked(); err != nil {
		return nil, err
	}
	return h.plugins[manifest.Name], nil
}

func (h *Host) Permission(name, permission string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	plugin, ok := h.plugins[name]
	if !ok {
		return false
	}
	if len(plugin.Manifest.Permissions) == 0 {
		return true
	}
	for _, item := range plugin.Manifest.Permissions {
		if item == permission || item == "*" {
			return true
		}
	}
	return false
}

func (h *Host) Get(name string) (Plugin, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	plugin, ok := h.plugins[name]
	if !ok {
		return Plugin{}, false
	}
	return *plugin, true
}

func (h *Host) Entry(name string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	plugin, ok := h.plugins[name]
	if !ok || !plugin.Enabled {
		return "", errors.New("plugin is not enabled")
	}
	return filepath.Join(h.root, name, plugin.Manifest.Version, filepath.Base(plugin.Manifest.Entry)), nil
}

func (h *Host) Remove(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.plugins[name]; !ok {
		return fmt.Errorf("unknown plugin %q", name)
	}
	delete(h.plugins, name)
	h.stopWorker(name)
	if err := os.RemoveAll(filepath.Join(h.root, name)); err != nil {
		return err
	}
	return h.persistLocked()
}

func (h *Host) SetEnabled(name string, enabled bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	plugin, ok := h.plugins[name]
	if !ok {
		return fmt.Errorf("unknown plugin %q", name)
	}
	plugin.Enabled = enabled
	if !enabled {
		go h.stopWorker(name)
	}
	return h.persistLocked()
}

func (h *Host) InvokeAction(ctx context.Context, name, action string, params map[string]any) ([]byte, error) {
	h.mu.Lock()
	plugin, ok := h.plugins[name]
	if !ok || !plugin.Enabled {
		h.mu.Unlock()
		return nil, errors.New("plugin is not enabled")
	}
	manifest := plugin.Manifest
	h.mu.Unlock()
	if len(manifest.Permissions) > 0 {
		allowed := false
		for _, permission := range manifest.Permissions {
			if permission == "action" || permission == "*" {
				allowed = true
			}
		}
		if !allowed {
			return nil, errors.New("plugin lacks the action permission")
		}
	}
	entry := filepath.Join(h.root, name, manifest.Version, filepath.Base(manifest.Entry))
	request, _ := json.Marshal(map[string]any{"action": action, "params": params})
	if manifest.Runtime == "worker" {
		return h.invokeWorker(ctx, name, entry, manifest, request)
	}
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, entry)
	for key, value := range manifest.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Env = append(cmd.Env, os.Environ()...)
	cmd.Stdin = bytes.NewReader(request)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("plugin %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (h *Host) invokeWorker(ctx context.Context, name, entry string, manifest agentapi.ModuleManifest, request []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		result, err := h.invokeWorkerOnce(ctx, name, entry, manifest, request)
		if err == nil {
			return result, nil
		}
		lastErr = err
		h.stopWorker(name)
	}
	return nil, lastErr
}

func (h *Host) invokeWorkerOnce(ctx context.Context, name, entry string, manifest agentapi.ModuleManifest, request []byte) ([]byte, error) {
	w, err := h.workerFor(name, entry, manifest)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.stdin.Write(append(request, '\n')); err != nil {
		h.stopWorker(name)
		return nil, err
	}
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := w.stdout.ReadBytes('\n')
		ch <- result{line: line, err: err}
	}()
	select {
	case result := <-ch:
		if result.err != nil {
			h.stopWorker(name)
			return nil, result.err
		}
		return bytes.TrimSpace(result.line), nil
	case <-ctx.Done():
		h.stopWorker(name)
		return nil, ctx.Err()
	case <-time.After(60 * time.Second):
		h.stopWorker(name)
		return nil, errors.New("module worker timeout")
	}
}

func (h *Host) workerFor(name, entry string, manifest agentapi.ModuleManifest) (*worker, error) {
	h.workerMu.Lock()
	defer h.workerMu.Unlock()
	for len(h.workers[name]) < 2 {
		w, err := h.startWorker(entry, manifest)
		if err != nil {
			if len(h.workers[name]) > 0 {
				break
			}
			return nil, err
		}
		h.workers[name] = append(h.workers[name], w)
	}
	if len(h.workers[name]) == 0 {
		return nil, errors.New("module worker is unavailable")
	}
	index := h.workerNext[name] % uint64(len(h.workers[name]))
	h.workerNext[name]++
	return h.workers[name][index], nil
}

func (h *Host) startWorker(entry string, manifest agentapi.ModuleManifest) (*worker, error) {
	cmd := exec.Command(entry)
	for key, value := range manifest.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Env = append(cmd.Env, os.Environ()...)
	cmd.Env = append(cmd.Env, "NGINX_UI_MODULE_WORKER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &worker{cmd: cmd, stdin: stdin, stdout: bufio.NewReaderSize(stdout, 64<<10)}, nil
}

// Rollback activates the newest retained local plugin version.
func (h *Host) Rollback(name string) (Plugin, error) {
	h.mu.Lock()
	plugin, ok := h.plugins[name]
	if !ok {
		h.mu.Unlock()
		return Plugin{}, errors.New("plugin is not installed")
	}
	current := plugin.Manifest.Version
	h.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(h.root, name))
	if err != nil {
		return Plugin{}, err
	}
	var selected agentapi.ModuleManifest
	var selectedInfo os.FileInfo
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == current {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(h.root, name, entry.Name(), ".manifest.json"))
		if err != nil {
			continue
		}
		var manifest agentapi.ModuleManifest
		if json.Unmarshal(raw, &manifest) != nil || manifest.Name != name || manifest.Version != entry.Name() {
			continue
		}
		if selectedInfo == nil || info.ModTime().After(selectedInfo.ModTime()) {
			selected = manifest
			selectedInfo = info
		}
	}
	if selectedInfo == nil {
		return Plugin{}, errors.New("no retained plugin version")
	}
	h.mu.Lock()
	h.stopWorker(name)
	h.plugins[name] = &Plugin{Manifest: selected, Enabled: true}
	if err := h.persistLocked(); err != nil {
		h.mu.Unlock()
		return Plugin{}, err
	}
	result := *h.plugins[name]
	h.mu.Unlock()
	return result, nil
}

// Health reports whether a local plugin and its optional worker are usable.
func (h *Host) Health(name string) string {
	h.mu.Lock()
	plugin, ok := h.plugins[name]
	h.mu.Unlock()
	if !ok || !plugin.Enabled {
		return "disabled"
	}
	h.workerMu.Lock()
	pool := h.workers[name]
	h.workerMu.Unlock()
	for _, worker := range pool {
		if worker.cmd.ProcessState != nil && worker.cmd.ProcessState.Exited() {
			return "worker-stopped"
		}
	}
	return "healthy"
}

// RestartWorker stops a worker; the next action starts a fresh one.
func (h *Host) RestartWorker(name string) { h.stopWorker(name) }

func (h *Host) stopWorker(name string) {
	h.workerMu.Lock()
	pool := h.workers[name]
	delete(h.workers, name)
	delete(h.workerNext, name)
	h.workerMu.Unlock()
	for _, w := range pool {
		_ = w.stdin.Close()
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
}

func (h *Host) Invoke(ctx context.Context, name, method, path, query string, body []byte) ([]byte, error) {
	h.mu.Lock()
	plugin, ok := h.plugins[name]
	if !ok || !plugin.Enabled {
		h.mu.Unlock()
		return nil, errors.New("plugin is not enabled")
	}
	manifest := plugin.Manifest
	h.mu.Unlock()
	entry := filepath.Join(h.root, name, manifest.Version, filepath.Base(manifest.Entry))
	request, _ := json.Marshal(map[string]any{
		"action": "http", "method": method, "path": path, "query": query, "body": string(body),
	})
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, entry)
	for key, value := range manifest.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Env = append(cmd.Env, os.Environ()...)
	cmd.Stdin = bytes.NewReader(request)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("plugin %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (h *Host) persistLocked() error {
	saved := state{Plugins: map[string]agentapi.ModuleManifest{}, Enabled: map[string]bool{}}
	for name, plugin := range h.plugins {
		saved.Plugins[name] = plugin.Manifest
		saved.Enabled[name] = plugin.Enabled
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return os.WriteFile(h.statePath, data, 0o600)
}
