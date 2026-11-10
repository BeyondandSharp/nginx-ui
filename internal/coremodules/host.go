// Package coremodules hosts capability modules for a core node. The same host
// runs on a full node and on a headless node; only the verifier and the
// artifact source differ. A module is a signed executable with a manifest that
// declares its routes, menu, permissions, features and runtime.
package coremodules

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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

const (
	// MaxArtifactSize bounds one module artifact.
	MaxArtifactSize = 128 << 20
	// MaxOutputSize bounds the one-shot action output.
	MaxOutputSize = 8 << 20
	// MaxErrorSize bounds the captured stderr of a failing action.
	MaxErrorSize = 64 << 10

	defaultExecTimeout   = 60 * time.Second
	defaultCollectTimeo  = 15 * time.Second
	defaultWorkerTimeout = 10 * time.Minute
	defaultWorkers       = 2
)

var (
	namePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// storeCapabilityPattern accepts the collection form documented by the
	// storage contract: store:<owner>/<name>, where both parts are a manifest
	// name. A module declares such a capability to consume a collection and
	// the same form in provides to own one.
	storeCapabilityPattern = regexp.MustCompile(`^store:[a-z0-9][a-z0-9-]{0,63}/[a-z0-9][a-z0-9-]{0,63}$`)
	// storeCapabilityPrefix is the literal prefix of a store capability. It is
	// defined next to the pattern so a malformed entry is still diagnosed as a
	// store entry rather than a generic capability.
	storeCapabilityPrefix = "store:"
)

// ErrNotEnabled reports an action on a module that is not installed or not
// enabled.
var ErrNotEnabled = errors.New("module is not enabled")

// ErrEntryMissing reports a module whose entry executable disappeared.
var ErrEntryMissing = errors.New("module entry is missing")

// Verifier validates a signed module manifest before installation. A nil
// verifier means the caller trusts the artifact source, which is the case for
// modules shipped with the core.
type Verifier func(ctx context.Context, manifest, signature []byte) error

// Config configures a module host.
type Config struct {
	Root string
	// DataRoot holds one private directory per module. It is the only place a
	// module may persist state, and it survives module upgrades.
	DataRoot       string
	Env            []string
	Verify         Verifier
	ExecTimeout    time.Duration
	CollectTimeout time.Duration
	WorkerTimeout  time.Duration
	MaxArtifact    int64
	Workers        int
	// Builtins are the modules compiled into the core. They are registered at
	// construction time and never installed from an artifact.
	Builtins []Builtin
	// ExtraEnv returns additional environment variables for one module. The
	// host appends them after the standard module variables. A nil function
	// adds nothing.
	ExtraEnv func(manifest agentapi.ModuleManifest) (map[string]string, error)
}

type module struct {
	manifest      agentapi.ModuleManifest
	builtin       bool
	installed     bool
	enabled       bool
	installedAt   time.Time
	lastCollected *time.Time
	lastError     string
	settings      map[string]string
}

type stateRecord struct {
	Manifest    agentapi.ModuleManifest `json:"manifest"`
	Enabled     bool                    `json:"enabled"`
	InstalledAt time.Time               `json:"installed_at,omitempty"`
	Settings    map[string]string       `json:"settings,omitempty"`
}

type stateFile struct {
	Modules  map[string]stateRecord   `json:"modules"`
	Builtins map[string]builtinRecord `json:"builtins,omitempty"`
}

// Host installs and runs modules below one root directory.
type Host struct {
	cfg       Config
	statePath string

	mu             sync.Mutex
	modules        map[string]*module
	builtins       map[string]Builtin
	builtinRecords map[string]builtinRecord

	workerMu   sync.Mutex
	workers    map[string][]*worker
	workerNext map[string]uint64

	// daemonOpMu serializes daemon start and stop so two lifecycle calls for
	// the same module cannot launch two processes. It is never held together
	// with h.mu, so a slow shutdown does not block Status, List or RunAction.
	daemonOpMu sync.Mutex
	// daemonMu guards only the daemons map, which keeps health checks and
	// action dispatch cheap while a process starts or stops.
	daemonMu sync.Mutex
	daemons  map[string]*daemon
}

// New creates a module host and loads its persisted state.
func New(cfg Config) (*Host, error) {
	if cfg.Root == "" {
		return nil, errors.New("module root is required")
	}
	if err := os.MkdirAll(cfg.Root, 0o700); err != nil {
		return nil, fmt.Errorf("create module root: %w", err)
	}
	if cfg.DataRoot == "" {
		cfg.DataRoot = filepath.Join(cfg.Root, "data")
	}
	if err := os.MkdirAll(cfg.DataRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create module data root: %w", err)
	}
	if cfg.ExecTimeout <= 0 {
		cfg.ExecTimeout = defaultExecTimeout
	}
	if cfg.CollectTimeout <= 0 {
		cfg.CollectTimeout = defaultCollectTimeo
	}
	if cfg.WorkerTimeout <= 0 {
		cfg.WorkerTimeout = defaultWorkerTimeout
	}
	if cfg.MaxArtifact <= 0 {
		cfg.MaxArtifact = MaxArtifactSize
	}
	if cfg.Workers <= 0 {
		cfg.Workers = defaultWorkers
	}
	host := &Host{
		cfg:            cfg,
		statePath:      filepath.Join(cfg.Root, "state.json"),
		modules:        make(map[string]*module),
		builtins:       make(map[string]Builtin),
		builtinRecords: make(map[string]builtinRecord),
		workers:        make(map[string][]*worker),
		workerNext:     make(map[string]uint64),
		daemons:        make(map[string]*daemon),
	}
	if err := host.load(); err != nil {
		return nil, err
	}
	if err := host.registerBuiltins(cfg.Builtins); err != nil {
		return nil, err
	}
	host.startBuiltinLifecycles()
	host.startDaemons()
	return host, nil
}

// Root returns the host storage root.
func (h *Host) Root() string { return h.cfg.Root }

// List returns every installed module, sorted by name.
func (h *Host) List() []agentapi.ModuleState {
	h.mu.Lock()
	names := make([]string, 0, len(h.modules))
	for name := range h.modules {
		names = append(names, name)
	}
	slices.Sort(names)
	states := make([]agentapi.ModuleState, 0, len(names))
	for _, name := range names {
		states = append(states, h.stateLocked(h.modules[name]))
	}
	h.mu.Unlock()
	for index := range states {
		states[index].Health = h.Health(states[index].Name)
	}
	return states
}

// Status returns the state of one module.
func (h *Host) Status(name string) (agentapi.ModuleState, bool) {
	h.mu.Lock()
	item, ok := h.modules[name]
	if !ok {
		h.mu.Unlock()
		return agentapi.ModuleState{Name: name, Installed: false, Enabled: false, Active: false}, false
	}
	state := h.stateLocked(item)
	h.mu.Unlock()
	state.Health = h.Health(name)
	return state, true
}

func (h *Host) stateLocked(item *module) agentapi.ModuleState {
	state := agentapi.ModuleState{
		Name:             item.manifest.Name,
		Version:          item.manifest.Version,
		Description:      item.manifest.Description,
		APIVersion:       item.manifest.APIVersion,
		Builtin:          item.builtin,
		Mandatory:        item.manifest.Mandatory,
		Workers:          item.manifest.Workers,
		Installed:        item.installed,
		Enabled:          item.enabled && item.installed,
		Active:           item.enabled && item.installed,
		SHA256:           strings.ToLower(item.manifest.SHA256),
		Entry:            item.manifest.Entry,
		Kind:             item.manifest.Kind,
		Runtime:          item.manifest.Runtime,
		Routes:           item.manifest.Routes,
		LegacyRoutes:     item.manifest.LegacyRoutes,
		Menu:             item.manifest.Menu,
		Settings:         item.manifest.Settings,
		Migrations:       item.manifest.Migrations,
		Permissions:      item.manifest.Permissions,
		Features:         item.manifest.Features,
		Dependencies:     item.manifest.Dependencies,
		Provides:         item.manifest.Provides,
		Capabilities:     item.manifest.Capabilities,
		CapabilityScopes: item.manifest.CapabilityScopes,
		Pages:            item.manifest.Pages,
		Env:              item.manifest.Env,
		LastError:        item.lastError,
		LastCollected:    item.lastCollected,
	}
	if !item.installedAt.IsZero() {
		installed := item.installedAt
		state.InstalledAt = &installed
	}
	if state.Enabled && !item.builtin {
		if _, err := h.entryPath(item.manifest); err != nil {
			state.Active = false
			state.Enabled = false
			state.LastError = err.Error()
		}
	}
	return state
}

// entryPath returns the entry executable of an installed manifest.
func (h *Host) entryPath(manifest agentapi.ModuleManifest) (string, error) {
	if manifest.Name == "" || manifest.Version == "" || manifest.Entry == "" {
		return "", ErrEntryMissing
	}
	path := filepath.Join(h.cfg.Root, manifest.Name, manifest.Version, filepath.Base(manifest.Entry))
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", ErrEntryMissing
	}
	return path, nil
}

// Executable returns the active entry path for a module.
func (h *Host) Executable(name string) (string, error) {
	h.mu.Lock()
	item, ok := h.modules[name]
	if !ok || !item.enabled {
		h.mu.Unlock()
		return "", ErrNotEnabled
	}
	if item.builtin {
		h.mu.Unlock()
		return "", ErrNotExecutable
	}
	manifest := item.manifest
	h.mu.Unlock()
	return h.entryPath(manifest)
}

// Permission reports whether an enabled module allows an operation. Modules
// without a permission list keep legacy access.
func (h *Host) Permission(name, permission string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	if !ok || !item.enabled {
		return false
	}
	if len(item.manifest.Permissions) == 0 {
		return true
	}
	for _, allowed := range item.manifest.Permissions {
		if allowed == permission || allowed == "*" {
			return true
		}
	}
	return false
}

// Health reports whether a module and its worker are usable.
func (h *Host) Health(name string) string {
	h.mu.Lock()
	item, ok := h.modules[name]
	if !ok {
		h.mu.Unlock()
		return "missing"
	}
	enabled := item.enabled
	installed := item.installed
	builtin := item.builtin
	manifest := item.manifest
	h.mu.Unlock()
	if !installed {
		return "uninstalled"
	}
	if !enabled {
		return "disabled"
	}
	if builtin {
		return "healthy"
	}
	if _, err := h.entryPath(manifest); err != nil {
		return "missing-entry"
	}
	if manifest.Runtime == "daemon" {
		if h.daemonHealthy(name) {
			return "healthy"
		}
		return "daemon-stopped"
	}
	h.workerMu.Lock()
	pool := append([]*worker(nil), h.workers[name]...)
	h.workerMu.Unlock()
	for _, item := range pool {
		if item.cmd.ProcessState != nil && item.cmd.ProcessState.Exited() {
			return "worker-stopped"
		}
	}
	return "healthy"
}

// Install verifies and activates a signed module artifact.
func (h *Host) Install(ctx context.Context, manifestRaw, signature, artifact []byte) (agentapi.ModuleState, error) {
	if h.cfg.Verify != nil {
		if err := h.cfg.Verify(ctx, manifestRaw, signature); err != nil {
			return agentapi.ModuleState{}, err
		}
	}
	var manifest agentapi.ModuleManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return agentapi.ModuleState{}, fmt.Errorf("decode module manifest: %w", err)
	}
	return h.InstallArtifact(ctx, manifest, artifact)
}

// InstallArtifact activates an artifact from a trusted source, such as the
// artifacts shipped with the core.
func (h *Host) InstallArtifact(_ context.Context, manifest agentapi.ModuleManifest, artifact []byte) (agentapi.ModuleState, error) {
	if int64(len(artifact)) > h.cfg.MaxArtifact {
		return agentapi.ModuleState{}, fmt.Errorf("module artifact exceeds %d bytes", h.cfg.MaxArtifact)
	}
	if err := validateManifest(manifest); err != nil {
		return agentapi.ModuleState{}, err
	}
	if manifest.Builtin {
		return agentapi.ModuleState{}, errors.New("builtin modules are compiled into the core and cannot be installed")
	}
	sum := sha256.Sum256(artifact)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), manifest.SHA256) {
		return agentapi.ModuleState{}, errors.New("module artifact checksum mismatch")
	}
	h.mu.Lock()
	if existing, ok := h.modules[manifest.Name]; ok && existing.builtin {
		h.mu.Unlock()
		return agentapi.ModuleState{}, fmt.Errorf("module %q is built into the core", manifest.Name)
	}
	if err := h.checkDependenciesLocked(manifest); err != nil {
		h.mu.Unlock()
		return agentapi.ModuleState{}, err
	}
	h.mu.Unlock()

	versionDir := filepath.Join(h.cfg.Root, manifest.Name, manifest.Version)
	if err := os.MkdirAll(versionDir, 0o700); err != nil {
		return agentapi.ModuleState{}, fmt.Errorf("create module version directory: %w", err)
	}
	entryPath := filepath.Join(versionDir, manifest.Entry)
	// Replace the entry through a temporary file: writing directly over a
	// module binary that a worker still runs fails with ETXTBSY on Linux,
	// while renaming a fresh file over it is allowed.
	tempPath := entryPath + ".tmp"
	if err := os.WriteFile(tempPath, artifact, 0o755); err != nil {
		return agentapi.ModuleState{}, fmt.Errorf("write module entry: %w", err)
	}
	if err := os.Rename(tempPath, entryPath); err != nil {
		_ = os.Remove(tempPath)
		return agentapi.ModuleState{}, fmt.Errorf("install module entry: %w", err)
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(versionDir, ".manifest.json"), raw, 0o600); err != nil {
		return agentapi.ModuleState{}, fmt.Errorf("write module manifest: %w", err)
	}

	h.mu.Lock()
	item, exists := h.modules[manifest.Name]
	if !exists {
		item = &module{}
		h.modules[manifest.Name] = item
	}
	item.manifest = manifest
	item.builtin = false
	item.installed = true
	item.enabled = true
	item.installedAt = time.Now().UTC()
	item.lastError = ""
	h.stopWorkerLocked(manifest.Name)
	state := h.stateLocked(item)
	err := h.persistLocked()
	h.mu.Unlock()
	if err != nil {
		return agentapi.ModuleState{}, err
	}
	if manifest.Runtime == "daemon" {
		if err := h.startDaemon(manifest.Name, manifest); err != nil {
			state.Health = h.Health(manifest.Name)
			return state, err
		}
	}
	state.Health = h.Health(manifest.Name)
	return state, nil
}

// Rollback activates the newest retained version that is not the current one.
func (h *Host) Rollback(name string) (agentapi.ModuleState, error) {
	h.mu.Lock()
	state, err := h.rollbackLocked(name)
	h.mu.Unlock()
	if err != nil {
		return agentapi.ModuleState{}, err
	}
	// A rollback changes the entry version, so the daemon must be replaced:
	// stop the old instance and start the newly selected version.
	if err := h.stopDaemon(name); err != nil {
		return agentapi.ModuleState{}, err
	}
	if manifest, ok := h.daemonManifest(name); ok {
		if err := h.startDaemon(name, manifest); err != nil {
			state.Health = h.Health(name)
			return state, err
		}
	}
	state.Health = h.Health(name)
	return state, nil
}

// rollbackLocked implements Rollback. The caller holds h.mu and must not call
// Health, which takes the same lock.
func (h *Host) rollbackLocked(name string) (agentapi.ModuleState, error) {
	item, ok := h.modules[name]
	if !ok {
		return agentapi.ModuleState{}, errors.New("module is not installed")
	}
	if item.builtin {
		return agentapi.ModuleState{}, errors.New("a builtin module cannot be rolled back")
	}
	current := item.manifest.Version
	entries, err := os.ReadDir(filepath.Join(h.cfg.Root, name))
	if err != nil {
		return agentapi.ModuleState{}, err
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
		raw, err := os.ReadFile(filepath.Join(h.cfg.Root, name, entry.Name(), ".manifest.json"))
		if err != nil {
			continue
		}
		var manifest agentapi.ModuleManifest
		if json.Unmarshal(raw, &manifest) != nil || validateManifest(manifest) != nil || manifest.Name != name {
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
	h.stopWorkerLocked(name)
	item.manifest = selected
	item.enabled = true
	state := h.stateLocked(item)
	if err := h.persistLocked(); err != nil {
		return agentapi.ModuleState{}, err
	}
	return state, nil
}

// Disable uninstalls a module without cascading. A module with enabled
// dependents is rejected.
func (h *Host) Disable(name string) error {
	_, err := h.Uninstall(name, false)
	return err
}

// Uninstall removes a module and its files and stops its workers. A builtin
// module stays compiled in; uninstalling it only removes it from the registry
// and stops serving its routes until it is installed again.
//
// With cascade, enabled dependents are removed first, deepest first. Without
// it, a dependent blocks the uninstall and the error lists the dependents. The
// returned names are the removed modules, dependents first.
func (h *Host) Uninstall(name string, cascade bool) ([]string, error) {
	h.mu.Lock()
	removed, err := h.uninstallLocked(name, cascade, make(map[string]bool))
	h.mu.Unlock()
	for _, removedName := range removed {
		_ = h.stopDaemon(removedName)
		h.applyBuiltinLifecycle(removedName, false)
	}
	return removed, err
}

// uninstallLocked implements Uninstall. The caller holds h.mu.
func (h *Host) uninstallLocked(name string, cascade bool, visited map[string]bool) ([]string, error) {
	item, ok := h.modules[name]
	if !ok || visited[name] {
		return nil, nil
	}
	visited[name] = true
	if item.manifest.Mandatory {
		return nil, fmt.Errorf("%w: %s cannot be uninstalled", ErrMandatory, name)
	}
	var removed []string
	if dependents := h.installedDependentsLocked(name); len(dependents) > 0 {
		if !cascade {
			return nil, dependencyError(name, dependents)
		}
		for _, dependent := range dependents {
			names, err := h.uninstallLocked(dependent, true, visited)
			if err != nil {
				return removed, err
			}
			removed = append(removed, names...)
		}
	}
	h.stopWorkerLocked(name)
	if item.builtin {
		item.installed = false
		item.enabled = false
	} else {
		if err := os.RemoveAll(filepath.Join(h.cfg.Root, item.manifest.Name)); err != nil {
			return removed, fmt.Errorf("remove module: %w", err)
		}
		delete(h.modules, name)
	}
	if err := h.persistLocked(); err != nil {
		return removed, err
	}
	return append(removed, name), nil
}

// PurgeData removes the private data directory of a module after it has been
// uninstalled. Module configuration kept in the core database or state file is
// not touched; only the module-private data directory is removed.
func (h *Host) PurgeData(name string) error {
	if !namePattern.MatchString(strings.TrimSpace(name)) {
		return fmt.Errorf("invalid module name %q", name)
	}
	dir := filepath.Join(h.cfg.DataRoot, name)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove module data: %w", err)
	}
	return nil
}

// SetEnabled toggles a module without removing its files. Enabling a builtin
// module installs it again; disabling one keeps it installed but stops serving
// its routes.
func (h *Host) SetEnabled(name string, enabled bool) error {
	h.mu.Lock()
	item, ok := h.modules[name]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("unknown module %q", name)
	}
	if !enabled && item.manifest.Mandatory {
		h.mu.Unlock()
		return fmt.Errorf("%w: %s cannot be disabled", ErrMandatory, name)
	}
	if enabled {
		if err := h.checkDependenciesLocked(item.manifest); err != nil {
			h.mu.Unlock()
			return err
		}
		item.installed = true
	} else if dependents := h.enabledDependentsLocked(name); len(dependents) > 0 {
		h.mu.Unlock()
		return dependencyError(name, dependents)
	}
	item.enabled = enabled
	if !enabled {
		h.stopWorkerLocked(name)
	}
	manifest := item.manifest
	builtin := item.builtin
	err := h.persistLocked()
	h.mu.Unlock()
	if err != nil {
		return err
	}
	h.applyBuiltinLifecycle(name, enabled)
	if builtin || manifest.Runtime != "daemon" {
		return nil
	}
	if enabled {
		return h.startDaemon(name, manifest)
	}
	return h.stopDaemon(name)
}

// startBuiltinLifecycles starts the services of every installed and enabled
// builtin. It is called once at construction, after the persisted state and the
// builtin registrations are known.
func (h *Host) startBuiltinLifecycles() {
	h.mu.Lock()
	names := make([]string, 0, len(h.builtins))
	for name, item := range h.modules {
		if !item.builtin || !item.installed || !item.enabled {
			continue
		}
		if _, ok := h.builtins[name].(BuiltinLifecycle); ok {
			names = append(names, name)
		}
	}
	h.mu.Unlock()
	for _, name := range names {
		h.applyBuiltinLifecycle(name, true)
	}
}

// applyBuiltinLifecycle starts or stops the background service of a builtin
// according to the module's current state. Modules without a lifecycle are
// ignored, and service errors do not change the module state.
func (h *Host) applyBuiltinLifecycle(name string, enabled bool) {
	h.mu.Lock()
	builtin, ok := h.builtins[name]
	active := enabled
	if module, exists := h.modules[name]; !exists || !module.installed || !module.enabled {
		active = false
	}
	h.mu.Unlock()
	if !ok {
		return
	}
	lifecycle, ok := builtin.(BuiltinLifecycle)
	if !ok {
		return
	}
	if active {
		_ = lifecycle.Start(context.Background())
		return
	}
	_ = lifecycle.Stop(context.Background())
}

// RestartWorker stops the worker pool of a module; the next action starts a
// fresh one.
func (h *Host) RestartWorker(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopWorkerLocked(name)
}

// RunDuplex starts a duplex module and pipes stdin/stdout until either side
// closes. The caller owns the transport (a WebSocket); the module owns the PTY.
func (h *Host) RunDuplex(ctx context.Context, name string, stdin io.Reader, stdout io.Writer) error {
	entry, env, _, err := h.execution(name)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, entry)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// RunAction executes one action on a module.
func (h *Host) RunAction(ctx context.Context, name, action string, params map[string]any) ([]byte, error) {
	if actioner, ok := h.builtinActioner(name); ok {
		return actioner.Handle(ctx, action, params)
	}
	if h.isBuiltin(name) {
		return nil, fmt.Errorf("builtin module %q does not handle actions", name)
	}
	entry, env, runtimeType, err := h.execution(name)
	if err != nil {
		return nil, err
	}
	if runtimeType == "daemon" {
		return h.runDaemon(ctx, name, action, params)
	}
	request, _ := json.Marshal(map[string]any{"action": action, "params": params})
	return h.run(ctx, name, entry, env, runtimeType, request)
}

// RunActionStream executes one streaming-capable action on a module. Unlike
// RunAction, the module runs as a one-shot child bound to ctx: a client
// disconnect cancels ctx and kills the process, which cancels the provider
// call it owns.
//
// The artifact answers with one typed start line (agentapi.ModuleStreamStart).
// A start line with Stream true is followed by raw body bytes until EOF:
// onStart is called once before the first chunk so the caller can write the
// response head, and each chunk is passed to onChunk. Any other start line is
// a complete buffered answer, returned verbatim for modulehttp.Write.
func (h *Host) RunActionStream(
	ctx context.Context, name, action string, params map[string]any,
	onStart func(agentapi.ModuleStreamStart) error, onChunk func([]byte) error,
) ([]byte, error) {
	if _, ok := h.builtinActioner(name); ok {
		return nil, fmt.Errorf("builtin module %q cannot stream actions", name)
	}
	if h.isBuiltin(name) {
		return nil, fmt.Errorf("builtin module %q does not handle actions", name)
	}
	entry, env, runtimeType, err := h.execution(name)
	if err != nil {
		return nil, err
	}
	if runtimeType == "daemon" {
		// A daemon answers plain HTTP over its unix socket, which carries one
		// complete response body. A streamed response would need a framed
		// daemon endpoint, so refuse it clearly instead of buffering the
		// whole stream silently.
		return nil, fmt.Errorf("daemon module %q does not support streaming actions yet", name)
	}
	request, _ := json.Marshal(map[string]any{"action": action, "params": params})
	return h.runStream(ctx, entry, env, request, onStart, onChunk)
}

// InvokeHTTP executes one HTTP-semantics request through the module action
// protocol.
func (h *Host) InvokeHTTP(ctx context.Context, name, method, path, query string, body []byte) ([]byte, error) {
	return h.RunAction(ctx, name, "http", map[string]any{
		"method": method, "path": path, "query": query, "body": string(body),
	})
}

// Collect runs a one-shot collector module and returns its raw JSON snapshot.
func (h *Host) Collect(ctx context.Context, name string, request agentapi.ModuleCollectRequest) (*agentapi.ModuleCollectResponse, error) {
	h.mu.Lock()
	item, ok := h.modules[name]
	if !ok || !item.enabled {
		h.mu.Unlock()
		return nil, ErrNotEnabled
	}
	manifest := item.manifest
	h.mu.Unlock()
	if request.Name != "" && request.Name != name {
		return nil, fmt.Errorf("module %q is not active", request.Name)
	}
	if manifest.Runtime == "worker" {
		return h.collectWorker(ctx, name, manifest, request)
	}
	entry, err := h.entryPath(manifest)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(request)
	runCtx, cancel := context.WithTimeout(ctx, h.cfg.CollectTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, entry)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = append(os.Environ(), h.moduleEnv(manifest)...)
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, limit: MaxOutputSize}
	cmd.Stderr = &limitedWriter{w: &stderr, limit: MaxErrorSize}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("module collect failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if !json.Valid(stdout.Bytes()) {
		return nil, errors.New("module returned invalid JSON")
	}
	now := time.Now().UTC()
	h.mu.Lock()
	item.lastCollected = &now
	item.lastError = ""
	_ = h.persistLocked()
	h.mu.Unlock()
	return &agentapi.ModuleCollectResponse{
		Name: name, Version: manifest.Version, CollectedAt: now,
		Data: json.RawMessage(stdout.Bytes()),
	}, nil
}

// collectWorker asks a persistent collector worker for a snapshot. The worker
// speaks the standard action protocol, so a dashboard refresh costs one pipe
// write instead of a process start.
func (h *Host) collectWorker(ctx context.Context, name string, manifest agentapi.ModuleManifest, request agentapi.ModuleCollectRequest) (*agentapi.ModuleCollectResponse, error) {
	params := map[string]any{"include": request.Include, "targets": request.Targets}
	raw, err := h.RunAction(ctx, name, "collect", params)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		OK       bool            `json:"ok"`
		Error    string          `json:"error"`
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode collector response: %w", err)
	}
	if !envelope.OK {
		if envelope.Error != "" {
			return nil, errors.New(envelope.Error)
		}
		return nil, errors.New("collector failed")
	}
	if len(envelope.Snapshot) == 0 || !json.Valid(envelope.Snapshot) {
		return nil, errors.New("collector returned no snapshot")
	}
	now := time.Now().UTC()
	h.mu.Lock()
	if item, ok := h.modules[name]; ok {
		item.lastCollected = &now
		item.lastError = ""
		_ = h.persistLocked()
	}
	h.mu.Unlock()
	return &agentapi.ModuleCollectResponse{
		Name: name, Version: manifest.Version, CollectedAt: now, Data: envelope.Snapshot,
	}, nil
}

// settingsFor returns the user values of a module.
func (h *Host) settingsFor(name string) map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if item, ok := h.modules[name]; ok && item.settings != nil {
		copied := make(map[string]string, len(item.settings))
		for key, value := range item.settings {
			copied[key] = value
		}
		return copied
	}
	return nil
}

// settingsEnv renders the effective settings as environment variables, with
// the declared default applied when the user has not set a value.
func settingsEnv(schema []agentapi.ModuleSetting, values map[string]string) []string {
	if len(schema) == 0 {
		return nil
	}
	env := make([]string, 0, len(schema))
	for _, setting := range schema {
		value, ok := values[setting.Key]
		if !ok {
			value = setting.Default
		}
		env = append(env, settingEnvKey(setting.Key)+"="+value)
	}
	return env
}

func settingEnvKey(key string) string {
	upper := strings.ToUpper(key)
	var builder strings.Builder
	builder.WriteString("NGINX_UI_SETTING_")
	for _, char := range upper {
		if (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			builder.WriteRune(char)
		} else {
			builder.WriteRune('_')
		}
	}
	return builder.String()
}

// ModuleSettings returns the schema and the user values of a module.
func (h *Host) ModuleSettings(name string) ([]agentapi.ModuleSetting, map[string]string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	if !ok {
		return nil, nil, false
	}
	values := make(map[string]string, len(item.manifest.Settings))
	for _, setting := range item.manifest.Settings {
		if value, set := item.settings[setting.Key]; set {
			values[setting.Key] = value
		} else {
			values[setting.Key] = setting.Default
		}
	}
	return item.manifest.Settings, values, true
}

// SetModuleSettings validates and persists the user values of a module. The
// worker is restarted so the next action sees the new environment.
func (h *Host) SetModuleSettings(name string, values map[string]string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	if !ok {
		return fmt.Errorf("unknown module %q", name)
	}
	schema := make(map[string]agentapi.ModuleSetting, len(item.manifest.Settings))
	for _, setting := range item.manifest.Settings {
		schema[setting.Key] = setting
	}
	validated := make(map[string]string, len(values))
	for key, value := range values {
		setting, ok := schema[key]
		if !ok {
			return fmt.Errorf("unknown setting %q", key)
		}
		normalized, err := validateSetting(setting, value)
		if err != nil {
			return err
		}
		validated[key] = normalized
	}
	item.settings = validated
	h.stopWorkerLocked(name)
	return h.persistLocked()
}

func validateSetting(setting agentapi.ModuleSetting, value string) (string, error) {
	switch setting.Type {
	case "bool":
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return "", fmt.Errorf("setting %q must be a boolean", setting.Key)
		}
		return strconv.FormatBool(parsed), nil
	case "int":
		if _, err := strconv.Atoi(strings.TrimSpace(value)); err != nil {
			return "", fmt.Errorf("setting %q must be an integer", setting.Key)
		}
		return strings.TrimSpace(value), nil
	case "select":
		if len(setting.Options) > 0 && !slices.Contains(setting.Options, value) {
			return "", fmt.Errorf("setting %q must be one of %v", setting.Key, setting.Options)
		}
		return value, nil
	default:
		return value, nil
	}
}

// execution resolves the entry, environment and runtime of a module.
func (h *Host) execution(name string) (entry string, env []string, runtimeType string, err error) {
	h.mu.Lock()
	item, ok := h.modules[name]
	if !ok || !item.enabled {
		h.mu.Unlock()
		return "", nil, "", ErrNotEnabled
	}
	if item.builtin {
		h.mu.Unlock()
		return "", nil, "", ErrNotExecutable
	}
	manifest := item.manifest
	h.mu.Unlock()
	entry, err = h.entryPath(manifest)
	if err != nil {
		return "", nil, "", err
	}
	if manifest.Runtime == "daemon" {
		// A daemon started at install/enable time and gets its environment
		// then. Request actions only need the socket, so skip the ExtraEnv
		// hook: it may issue a fresh storage grant per call.
		return entry, nil, manifest.Runtime, nil
	}
	return entry, h.moduleEnv(manifest), manifest.Runtime, nil
}

func (h *Host) moduleEnv(manifest agentapi.ModuleManifest) []string {
	dataDir := filepath.Join(h.cfg.DataRoot, manifest.Name)
	_ = os.MkdirAll(dataDir, 0o700)
	env := []string{
		"NGINX_UI_MODULE_NAME=" + manifest.Name,
		"NGINX_UI_MODULE_VERSION=" + manifest.Version,
		"NGINX_UI_MODULE_DATA_DIR=" + dataDir,
		// The node database root is the module data root: a node module keeps
		// its per-node state below NGINX_UI_NODE_DB_ROOT/<node_key>/, and the
		// agent (or the local core) keeps every module's private state below
		// the same data root.
		"NGINX_UI_NODE_DB_ROOT=" + h.cfg.DataRoot,
	}
	env = append(env, h.cfg.Env...)
	if h.cfg.ExtraEnv != nil {
		extra, err := h.cfg.ExtraEnv(manifest)
		if err == nil {
			keys := make([]string, 0, len(extra))
			for key := range extra {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				env = append(env, key+"="+extra[key])
			}
		}
	}
	env = append(env, settingsEnv(manifest.Settings, h.settingsFor(manifest.Name))...)
	keys := make([]string, 0, len(manifest.Env))
	for key := range manifest.Env {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		env = append(env, key+"="+manifest.Env[key])
	}
	return env
}

// runStream starts the artifact as a one-shot child, writes the request line,
// reads the typed start line and then relays the raw stream to the caller.
// stdin is closed after the request line, so a module that only handles one
// request exits on EOF even without a stream marker.
func (h *Host) runStream(
	ctx context.Context, entry string, env []string, request []byte,
	onStart func(agentapi.ModuleStreamStart) error, onChunk func([]byte) error,
) ([]byte, error) {
	cmd := exec.CommandContext(ctx, entry)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = append(os.Environ(), env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, limit: MaxErrorSize}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	waited := false
	defer func() {
		_ = stdin.Close()
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if _, err := stdin.Write(append(request, '\n')); err != nil {
		return nil, fmt.Errorf("module stream request: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	_ = stdin.Close()

	reader := bufio.NewReaderSize(stdout, 64<<10)
	line, err := reader.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return nil, fmt.Errorf("module stream start: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var start agentapi.ModuleStreamStart
	if err := json.Unmarshal(bytes.TrimSpace(line), &start); err != nil {
		return nil, fmt.Errorf("module stream start line: %w", err)
	}
	if !start.Stream {
		// A buffered answer needs no chunk callback; the caller writes the
		// line with modulehttp.Write. Wait for the child so a failure is still
		// reported instead of silently returning a partial answer.
		waited = true
		if err := cmd.Wait(); err != nil {
			return nil, fmt.Errorf("module stream answer failed: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return bytes.TrimSpace(line), nil
	}
	if onStart != nil {
		if err := onStart(start); err != nil {
			return nil, err
		}
	}
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := reader.Read(buffer)
		if n > 0 && onChunk != nil {
			if err := onChunk(buffer[:n]); err != nil {
				return nil, err
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("module stream: %w: %s", readErr, strings.TrimSpace(stderr.String()))
	}
	waited = true
	err = cmd.Wait()
	if ctx.Err() != nil {
		// The client disconnected; the process was killed on purpose.
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("module stream failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil, nil
}

func (h *Host) run(ctx context.Context, name, entry string, env []string, runtimeType string, request []byte) ([]byte, error) {
	if runtimeType == "worker" {
		return h.runWorker(ctx, name, entry, env, request)
	}
	runCtx, cancel := context.WithTimeout(ctx, h.cfg.ExecTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, entry)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(request)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, limit: MaxOutputSize}
	cmd.Stderr = &limitedWriter{w: &stderr, limit: MaxErrorSize}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("module action failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (h *Host) runWorker(ctx context.Context, name, entry string, env []string, request []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		result, err := h.runWorkerOnce(ctx, name, entry, env, request)
		if err == nil {
			return result, nil
		}
		lastErr = err
		h.RestartWorker(name)
	}
	return nil, lastErr
}

func (h *Host) runWorkerOnce(ctx context.Context, name, entry string, env []string, request []byte) ([]byte, error) {
	worker, err := h.workerFor(name, entry, env, h.workerLimit(name))
	if err != nil {
		return nil, err
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if _, err := worker.stdin.Write(append(request, '\n')); err != nil {
		h.RestartWorker(name)
		return nil, err
	}
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := worker.stdout.ReadBytes('\n')
		ch <- result{line: line, err: err}
	}()
	select {
	case result := <-ch:
		if result.err != nil {
			h.RestartWorker(name)
			return nil, result.err
		}
		return bytes.TrimSpace(result.line), nil
	case <-ctx.Done():
		h.RestartWorker(name)
		return nil, ctx.Err()
	case <-time.After(h.cfg.WorkerTimeout):
		h.RestartWorker(name)
		return nil, errors.New("module worker timeout")
	}
}

// workerLimit returns the per-module worker pool size. Reading the manifest
// happens before workerMu is taken so the two locks never nest.
func (h *Host) workerLimit(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if item, ok := h.modules[name]; ok && item.manifest.Workers > 0 {
		return item.manifest.Workers
	}
	return h.cfg.Workers
}

func (h *Host) workerFor(name, entry string, env []string, limit int) (*worker, error) {
	h.workerMu.Lock()
	defer h.workerMu.Unlock()
	for len(h.workers[name]) < limit {
		item, err := startWorker(entry, env)
		if err != nil {
			if len(h.workers[name]) > 0 {
				break
			}
			return nil, err
		}
		h.workers[name] = append(h.workers[name], item)
	}
	if len(h.workers[name]) == 0 {
		return nil, errors.New("module worker is unavailable")
	}
	index := h.workerNext[name] % uint64(len(h.workers[name]))
	h.workerNext[name]++
	return h.workers[name][index], nil
}

type worker struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	mu     sync.Mutex
}

func startWorker(entry string, env []string) (*worker, error) {
	cmd := exec.Command(entry)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = append(os.Environ(), env...)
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

// stopWorkerLocked stops the workers of one module. The caller holds h.mu.
func (h *Host) stopWorkerLocked(name string) {
	h.workerMu.Lock()
	pool := h.workers[name]
	delete(h.workers, name)
	delete(h.workerNext, name)
	h.workerMu.Unlock()
	for _, item := range pool {
		_ = item.stdin.Close()
		_ = item.cmd.Process.Kill()
		_ = item.cmd.Wait()
	}
}

func (h *Host) load() error {
	raw, err := os.ReadFile(h.statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var file stateFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return fmt.Errorf("decode module state: %w", err)
	}
	for name, record := range file.Modules {
		h.modules[name] = &module{
			manifest:    record.Manifest,
			installed:   true,
			enabled:     record.Enabled,
			installedAt: record.InstalledAt,
			settings:    record.Settings,
		}
	}
	for name, record := range file.Builtins {
		h.builtinRecords[name] = record
	}
	return nil
}

func (h *Host) persistLocked() error {
	file := stateFile{
		Modules:  make(map[string]stateRecord, len(h.modules)),
		Builtins: make(map[string]builtinRecord, len(h.builtins)),
	}
	for name, item := range h.modules {
		if item.builtin {
			file.Builtins[name] = builtinRecord{
				Installed: item.installed, Enabled: item.enabled, Settings: item.settings,
			}
			continue
		}
		file.Modules[name] = stateRecord{
			Manifest: item.manifest, Enabled: item.enabled, InstalledAt: item.installedAt,
			Settings: item.settings,
		}
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return err
	}
	tmp := h.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.statePath)
}

var (
	allowedPermissions = map[string]bool{
		"action": true, "http": true, "websocket": true, "secrets": true,
		"collect": true, "database": true, "ui": true, "*": true,
	}
	allowedMethods = map[string]bool{
		"GET": true, "POST": true, "PUT": true, "PATCH": true,
		"DELETE": true, "HEAD": true, "OPTIONS": true,
	}
)

func validateManifest(manifest agentapi.ModuleManifest) error {
	if !namePattern.MatchString(manifest.Name) {
		return errors.New("invalid module name")
	}
	if !versionPattern.MatchString(manifest.Version) {
		return errors.New("invalid module version")
	}
	if manifest.Mandatory && !manifest.Builtin {
		return errors.New("only a builtin module can be mandatory")
	}
	if manifest.APIVersion == "" {
		return errors.New("module api version is required")
	}
	// Runtime selects how the host executes an artifact:
	//   "" or "action"  one short-lived process per action
	//   "collect"       one-shot collector snapshot
	//   "http"          one-shot process that answers HTTP semantics
	//   "worker"        a persistent JSON-lines pool
	//   "duplex"        stdio piped to a WebSocket transport
	//   "daemon"        a supervised resident process that serves actions as
	//                   HTTP over a private unix socket and stays up until the
	//                   module is disabled, uninstalled or the host closes
	//   "builtin"       in-process; only valid together with the builtin flag
	switch manifest.Runtime {
	case "", "action", "collect", "duplex", "http", "worker", "daemon":
	case "builtin":
		if !manifest.Builtin {
			return errors.New(`runtime "builtin" requires the builtin flag`)
		}
	default:
		return fmt.Errorf("unsupported module runtime %q", manifest.Runtime)
	}
	if manifest.GOOS != "" && manifest.GOARCH != "" &&
		(manifest.GOOS != runtime.GOOS || manifest.GOARCH != runtime.GOARCH) {
		return fmt.Errorf("module targets %s/%s, core is %s/%s", manifest.GOOS, manifest.GOARCH, runtime.GOOS, runtime.GOARCH)
	}
	if manifest.Entry == "" || filepath.IsAbs(manifest.Entry) || strings.Contains(manifest.Entry, "..") {
		return errors.New("invalid module entry")
	}
	if len(manifest.SHA256) != sha256.Size*2 {
		return errors.New("invalid module checksum")
	}
	if _, err := hex.DecodeString(manifest.SHA256); err != nil {
		return errors.New("invalid module checksum")
	}
	for _, permission := range manifest.Permissions {
		if !allowedPermissions[permission] {
			return fmt.Errorf("unknown module permission %q", permission)
		}
	}
	for _, route := range manifest.Routes {
		if !allowedMethods[strings.ToUpper(strings.TrimSpace(route.Method))] {
			return fmt.Errorf("invalid module route method %q", route.Method)
		}
		if strings.TrimSpace(route.Path) == "" {
			return errors.New("module route path is required")
		}
	}
	for _, route := range manifest.LegacyRoutes {
		if !strings.HasPrefix(strings.TrimSpace(route.Prefix), "/") {
			return fmt.Errorf("module legacy prefix %q must start with /", route.Prefix)
		}
	}
	for _, menu := range manifest.Menu {
		if strings.TrimSpace(menu.Title) == "" || strings.TrimSpace(menu.Path) == "" {
			return errors.New("module menu entries need a title and a path")
		}
	}
	for _, dependency := range manifest.Dependencies {
		if !namePattern.MatchString(dependency) {
			return fmt.Errorf("invalid module dependency %q", dependency)
		}
		if dependency == manifest.Name {
			return fmt.Errorf("module %q depends on itself", manifest.Name)
		}
	}
	for _, page := range manifest.Pages {
		if !strings.HasPrefix(page, "/") || strings.Contains(page, "?") || strings.Contains(page, "#") {
			return fmt.Errorf("invalid module page %q", page)
		}
		if page != "/" && strings.HasSuffix(page, "/") {
			return fmt.Errorf("module page %q must not end with /", page)
		}
	}
	for capability, scope := range manifest.CapabilityScopes {
		if scope != "local" && scope != "node" {
			return fmt.Errorf("capability %q has invalid scope %q (want local or node)", capability, scope)
		}
		if !slices.Contains(manifest.Capabilities, capability) {
			return fmt.Errorf("capability scope refers to undeclared capability %q", capability)
		}
	}
	// A store capability is a collection grant: a consumer lists it in
	// capabilities, a provider lists the collection it owns in provides. The
	// extended store:<owner>/<name> form is valid only with the database
	// permission, because that is the permission the storage host uses when it
	// issues a gateway token and registers a provider.
	hasDatabasePermission := slices.Contains(manifest.Permissions, "database") ||
		slices.Contains(manifest.Permissions, "*")
	seenCapabilities := make(map[string]bool, len(manifest.Provides)+len(manifest.Capabilities))
	for _, capability := range append(append([]string{}, manifest.Provides...), manifest.Capabilities...) {
		if strings.HasPrefix(capability, storeCapabilityPrefix) {
			if !storeCapabilityPattern.MatchString(capability) {
				return fmt.Errorf("invalid store capability %q (want store:<owner>/<name>)", capability)
			}
			if !hasDatabasePermission {
				collection := strings.TrimPrefix(capability, storeCapabilityPrefix)
				return fmt.Errorf("store collection %q requires the database permission", collection)
			}
		} else if !namePattern.MatchString(capability) {
			return fmt.Errorf("invalid capability name %q", capability)
		}
		if seenCapabilities[capability] {
			return fmt.Errorf("duplicate capability %q", capability)
		}
		seenCapabilities[capability] = true
	}
	for key := range manifest.Env {
		if strings.TrimSpace(key) == "" || strings.Contains(key, "=") {
			return fmt.Errorf("invalid module environment key %q", key)
		}
	}
	seenSettings := make(map[string]bool, len(manifest.Settings))
	for _, setting := range manifest.Settings {
		key := strings.TrimSpace(setting.Key)
		if !namePattern.MatchString(key) {
			return fmt.Errorf("invalid module setting key %q", setting.Key)
		}
		if seenSettings[key] {
			return fmt.Errorf("duplicate module setting %q", key)
		}
		seenSettings[key] = true
		switch setting.Type {
		case "string":
		case "bool":
			if setting.Default != "" {
				if _, err := strconv.ParseBool(setting.Default); err != nil {
					return fmt.Errorf("setting %q has an invalid boolean default", key)
				}
			}
		case "int":
			if setting.Default != "" {
				if _, err := strconv.Atoi(setting.Default); err != nil {
					return fmt.Errorf("setting %q has an invalid integer default", key)
				}
			}
		case "select":
			if len(setting.Options) == 0 {
				return fmt.Errorf("setting %q needs options", key)
			}
			if setting.Default != "" && !slices.Contains(setting.Options, setting.Default) {
				return fmt.Errorf("setting %q default is not one of its options", key)
			}
		default:
			return fmt.Errorf("unsupported setting type %q", setting.Type)
		}
	}
	return nil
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
