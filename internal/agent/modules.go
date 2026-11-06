package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

const (
	moduleCollectTimeout = 15 * time.Second
	moduleMaxArtifact    = 128 << 20
	moduleMaxOutput      = 8 << 20
)

var (
	moduleNamePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	moduleVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

type moduleStateFile struct {
	State agentapi.ModuleState `json:"state"`
}

// ModuleHost installs signed collector artifacts below the agent data dir and
// executes the active one on demand. It deliberately does not parse the
// collector's output: that belongs to the controller.
type ModuleHost struct {
	root        string
	statePath   string
	store       *Store
	env         []string
	mu          sync.Mutex
	state       agentapi.ModuleState
	maxSize     int64
	execTimeout time.Duration
	workerMu    sync.Mutex
	workers     []*moduleWorker
	workerNext  uint64
}

// NewModuleHost creates the host. The root is dataDir/modules.
func NewModuleHost(dataDir string, store *Store, env []string) (*ModuleHost, error) {
	if dataDir == "" {
		return nil, errors.New("agent data directory is required")
	}
	return NewModuleHostWithRoot(filepath.Join(dataDir, "modules"), store, env)
}

// NewModuleHostWithRoot creates a host below an explicit directory. Collector
// and duplex modules use separate roots so installing one never replaces the
// other.
func NewModuleHostWithRoot(root string, store *Store, env []string) (*ModuleHost, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create module directory: %w", err)
	}
	host := &ModuleHost{
		root:        root,
		statePath:   filepath.Join(root, "state.json"),
		store:       store,
		env:         env,
		maxSize:     moduleMaxArtifact,
		execTimeout: moduleCollectTimeout,
	}
	_ = host.loadState()
	return host, nil
}

// Executable returns the active module entry path for a duplex module.
func (h *ModuleHost) Executable(name string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.state.Enabled || !h.state.Active || h.state.Name != name {
		return "", errors.New("module is not enabled")
	}
	entry := h.state.Entry
	if entry == "" {
		return "", errors.New("module entry is missing")
	}
	path := filepath.Join(h.root, h.state.Name, h.state.Version, entry)
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return "", errors.New("module entry is missing")
	}
	return path, nil
}

// Permission reports whether the active module allows an operation. Modules
// that predate permissions have an empty list and retain legacy access.
func (h *ModuleHost) Permission(permission string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.state.Enabled || !h.state.Active {
		return false
	}
	if len(h.state.Permissions) == 0 {
		return true
	}
	for _, allowed := range h.state.Permissions {
		if allowed == permission || allowed == "*" {
			return true
		}
	}
	return false
}

// Health reports whether the module entry and any worker are usable.
func (h *ModuleHost) Health() string {
	h.mu.Lock()
	enabled, active, entry := h.state.Enabled, h.state.Active, h.state.Entry
	name, version := h.state.Name, h.state.Version
	h.mu.Unlock()
	if !enabled || !active {
		return "disabled"
	}
	if entry == "" {
		return "missing-entry"
	}
	if info, err := os.Stat(filepath.Join(h.root, name, version, filepath.Base(entry))); err != nil || info.IsDir() {
		return "missing-entry"
	}
	h.workerMu.Lock()
	pool := append([]*moduleWorker(nil), h.workers...)
	h.workerMu.Unlock()
	for _, worker := range pool {
		if worker.cmd.ProcessState != nil && worker.cmd.ProcessState.Exited() {
			return "worker-stopped"
		}
	}
	return "healthy"
}

// Status returns the persisted module state.
func (h *ModuleHost) Status() agentapi.ModuleState {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.state
	if state.Enabled {
		entry := state.Entry
		if entry == "" {
			entry = "collector"
		}
		if info, err := os.Stat(filepath.Join(h.root, state.Name, state.Version, entry)); err != nil || info.IsDir() {
			state.Active = false
			state.Enabled = false
			state.LastError = "collector entry is missing"
		}
	}
	return state
}

// Install verifies and activates a signed module artifact.
func (h *ModuleHost) Install(ctx context.Context, manifestRaw, signature, artifact []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if int64(len(artifact)) > h.maxSize {
		return fmt.Errorf("module artifact exceeds %d bytes", h.maxSize)
	}
	if err := h.verifySignature(ctx, manifestRaw, signature); err != nil {
		return err
	}

	var manifest agentapi.ModuleManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return fmt.Errorf("decode module manifest: %w", err)
	}
	if err := validateManifest(&manifest); err != nil {
		return err
	}
	sum := sha256.Sum256(artifact)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), manifest.SHA256) {
		return errors.New("module artifact checksum mismatch")
	}

	moduleDir := filepath.Join(h.root, manifest.Name)
	versionDir := filepath.Join(moduleDir, manifest.Version)
	if err := os.MkdirAll(versionDir, 0o700); err != nil {
		return fmt.Errorf("create module version directory: %w", err)
	}
	entryPath := filepath.Join(versionDir, manifest.Entry)
	if err := os.WriteFile(entryPath, artifact, 0o755); err != nil {
		return fmt.Errorf("write module entry: %w", err)
	}
	if err := os.WriteFile(filepath.Join(versionDir, ".manifest.json"), manifestRaw, 0o600); err != nil {
		return fmt.Errorf("write module manifest: %w", err)
	}
	now := time.Now().UTC()
	h.stopWorker()
	h.state = agentapi.ModuleState{
		Name:         manifest.Name,
		Version:      manifest.Version,
		APIVersion:   manifest.APIVersion,
		Enabled:      true,
		Active:       true,
		SHA256:       strings.ToLower(manifest.SHA256),
		Entry:        manifest.Entry,
		InstalledAt:  &now,
		Kind:         manifest.Kind,
		Runtime:      manifest.Runtime,
		Routes:       manifest.Routes,
		LegacyRoutes: manifest.LegacyRoutes,
		Menu:         manifest.Menu,
		Migrations:   manifest.Migrations,
		Permissions:  manifest.Permissions,
		Features:     manifest.Features,
		Dependencies: manifest.Dependencies,
		Env:          manifest.Env,
	}
	if err := h.persistLocked(); err != nil {
		return err
	}
	return nil
}

// Rollback activates the newest previously installed version that still has a
// retained manifest.
func (h *ModuleHost) Rollback(name string) (agentapi.ModuleState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if name == "" {
		name = h.state.Name
	}
	if name == "" || h.state.Name != name {
		return agentapi.ModuleState{}, errors.New("module is not installed")
	}
	moduleDir := filepath.Join(h.root, name)
	entries, err := os.ReadDir(moduleDir)
	if err != nil {
		return agentapi.ModuleState{}, err
	}
	var selected agentapi.ModuleManifest
	var selectedInfo os.FileInfo
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == h.state.Version {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(moduleDir, entry.Name(), ".manifest.json"))
		if err != nil {
			continue
		}
		var manifest agentapi.ModuleManifest
		if json.Unmarshal(raw, &manifest) != nil || validateManifest(&manifest) != nil {
			continue
		}
		if selectedInfo == nil || info.ModTime().After(selectedInfo.ModTime()) {
			selected = manifest
			selectedInfo = info
		}
	}
	if selectedInfo == nil {
		return agentapi.ModuleState{}, errors.New("no retained module version")
	}
	h.stopWorker()
	now := time.Now().UTC()
	h.state = agentapi.ModuleState{
		Name: selected.Name, Version: selected.Version, APIVersion: selected.APIVersion,
		Enabled: true, Active: true, SHA256: strings.ToLower(selected.SHA256),
		Entry: selected.Entry, InstalledAt: &now, Kind: selected.Kind, Runtime: selected.Runtime,
		Routes: selected.Routes, LegacyRoutes: selected.LegacyRoutes, Menu: selected.Menu, Migrations: selected.Migrations,
		Permissions: selected.Permissions, Features: selected.Features, Env: selected.Env,
	}
	if err := h.persistLocked(); err != nil {
		return agentapi.ModuleState{}, err
	}
	return h.state, nil
}

// Disable removes the active module from disk.
func (h *ModuleHost) Disable(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if name == "" {
		name = h.state.Name
	}
	if name == "" {
		return nil
	}
	if !moduleNamePattern.MatchString(name) {
		return errors.New("invalid module name")
	}
	if err := os.RemoveAll(filepath.Join(h.root, name)); err != nil {
		return fmt.Errorf("remove module: %w", err)
	}
	h.stopWorker()
	h.state = agentapi.ModuleState{Name: name, Enabled: false, Active: false}
	return h.persistLocked()
}

// Collect executes the active module and returns its raw JSON snapshot.
func (h *ModuleHost) Collect(ctx context.Context, request agentapi.ModuleCollectRequest) (*agentapi.ModuleCollectResponse, error) {
	h.mu.Lock()
	state := h.state
	h.mu.Unlock()

	if !state.Enabled || !state.Active {
		return nil, errors.New("collector module is not enabled")
	}
	if request.Name != "" && request.Name != state.Name {
		return nil, fmt.Errorf("module %q is not active", request.Name)
	}
	entry := state.Entry
	if entry == "" {
		entry = "collector"
	}
	entryPath := filepath.Join(h.root, state.Name, state.Version, entry)
	if info, err := os.Stat(entryPath); err != nil || info.IsDir() {
		return nil, errors.New("collector module entry is missing")
	}

	execCtx, cancel := context.WithTimeout(ctx, h.execTimeout)
	defer cancel()
	body, _ := json.Marshal(request)
	cmd := exec.CommandContext(execCtx, entryPath)
	cmd.Dir = filepath.Dir(entryPath)
	cmd.Env = append(os.Environ(), h.env...)
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, limit: moduleMaxOutput}
	cmd.Stderr = &limitedWriter{w: &stderr, limit: 64 << 10}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("collector failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if !json.Valid(stdout.Bytes()) {
		return nil, errors.New("collector returned invalid JSON")
	}
	now := time.Now().UTC()
	h.mu.Lock()
	h.state.LastCollected = &now
	h.state.LastError = ""
	_ = h.persistLocked()
	h.mu.Unlock()

	return &agentapi.ModuleCollectResponse{
		Name: state.Name, Version: state.Version, CollectedAt: now,
		Data: json.RawMessage(stdout.Bytes()),
	}, nil
}

func (h *ModuleHost) verifySignature(ctx context.Context, manifest, signature []byte) error {
	if len(signature) != ed25519.SignatureSize {
		return errors.New("module signature has invalid length")
	}
	principal, ok := principalFromContext(ctx)
	if !ok {
		return errors.New("module installation requires a paired controller")
	}
	credential, err := h.store.LookupControllerCredential(ctx, principal.CredentialID)
	if err != nil {
		return fmt.Errorf("lookup controller credential: %w", err)
	}
	if !ed25519.Verify(credential.PublicKey, manifest, signature) {
		return errors.New("module manifest signature is invalid")
	}
	return nil
}

func validateManifest(manifest *agentapi.ModuleManifest) error {
	if !moduleNamePattern.MatchString(manifest.Name) {
		return errors.New("invalid module name")
	}
	if !moduleVersionPattern.MatchString(manifest.Version) {
		return errors.New("invalid module version")
	}
	if manifest.APIVersion != "collect.v1" && manifest.APIVersion != "duplex.v1" && manifest.APIVersion != "action.v1" {
		return fmt.Errorf("unsupported module API %q", manifest.APIVersion)
	}
	if manifest.GOOS != runtime.GOOS || manifest.GOARCH != runtime.GOARCH {
		return fmt.Errorf("module targets %s/%s, agent is %s/%s", manifest.GOOS, manifest.GOARCH, runtime.GOOS, runtime.GOARCH)
	}
	if manifest.Entry == "" || filepath.IsAbs(manifest.Entry) || strings.Contains(manifest.Entry, "..") {
		return errors.New("invalid module entry")
	}
	if len(manifest.SHA256) != sha256.Size*2 {
		return errors.New("invalid module checksum")
	}
	return nil
}

func (h *ModuleHost) loadState() error {
	raw, err := os.ReadFile(h.statePath)
	if err != nil {
		return err
	}
	var file moduleStateFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return err
	}
	h.state = file.State
	return nil
}

func (h *ModuleHost) persistLocked() error {
	if h.state.Name == "" {
		_ = os.Remove(h.statePath)
		return nil
	}
	raw, err := json.Marshal(moduleStateFile{State: h.state})
	if err != nil {
		return err
	}
	tmp := h.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.statePath)
}

type limitedWriter struct {
	w     io.Writer
	limit int64
	seen  int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	remaining := w.limit - w.seen
	if remaining <= 0 {
		return 0, errors.New("output limit exceeded")
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := w.w.Write(p)
	w.seen += int64(n)
	return n, err
}

// base64 helper shared by the HTTP handlers.
func decodeModulePayload(value string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(value)
}
