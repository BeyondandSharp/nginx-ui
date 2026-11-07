package coremodules

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/gin-gonic/gin"
)

// ErrMandatory reports an operation that would remove or disable a mandatory
// module. Mandatory modules are part of every instance: local accounts and the
// settings center must always be available, so the host refuses to remove them.
var ErrMandatory = errors.New("module is mandatory")

// ErrDependents reports an uninstall blocked by enabled modules that declare a
// hard dependency on the target.
var ErrDependents = errors.New("module has enabled dependents")

// ErrNotExecutable reports an operation that needs a module artifact on a
// builtin module, which runs inside the core process.
var ErrNotExecutable = errors.New("builtin module has no executable")

// Builtin is a module compiled into the core instead of shipped as a signed
// artifact. It runs in-process, so it uses core services directly, but the host
// tracks it like any other module: registry, navigation, dependencies and
// lifecycle. A builtin has no entry executable and cannot be rolled back.
type Builtin interface {
	Manifest() agentapi.ModuleManifest
}

// BuiltinLifecycle is implemented by builtins that own a background service.
// The host starts it when the module is installed and enabled and stops it when
// the module is disabled or uninstalled. Both calls must be idempotent.
type BuiltinLifecycle interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// MountPoints are the router groups a builtin module may attach to. They mirror
// the three authorization levels of the core API, so a capability moves into a
// module without changing its public paths or its guards.
type MountPoints struct {
	// Public is reachable before sign-in. Use it only for sign-in, callbacks
	// and capability discovery.
	Public *gin.RouterGroup
	// Local is authenticated and controller-local: it never proxies to a
	// selected remote node. Use it for account and controller state.
	Local *gin.RouterGroup
	// Proxy is authenticated and proxy-aware. This is where a capability page
	// mounts, because it may target the selected node.
	Proxy *gin.RouterGroup
	// WebSocket is the authenticated WebSocket group. Use it for a duplex or
	// server-push endpoint a capability owns.
	WebSocket *gin.RouterGroup
	// Setup is the first-run setup group. Use it only for routes that must be
	// reachable before the instance is configured.
	Setup *gin.RouterGroup
	// LocalWebSocket is authenticated but never proxied to a remote node. Use
	// it for controller-local streams.
	LocalWebSocket *gin.RouterGroup
	// Root is the engine root, for public routes that do not live under /api,
	// such as the maintenance page served to site visitors.
	Root *gin.RouterGroup
}

// BuiltinRouter is a builtin module that owns HTTP routes. Mount runs once at
// startup, and each group already carries the middleware of its level.
type BuiltinRouter interface {
	Builtin
	Mount(points MountPoints)
}

// BuiltinActioner is a builtin module that answers the action protocol
// in-process, so callers keep using nodemodule.Run for both module kinds.
type BuiltinActioner interface {
	Builtin
	Handle(ctx context.Context, action string, params map[string]any) ([]byte, error)
}

// builtinRecord is the persisted lifecycle state of one builtin module. The
// manifest itself stays in code; only the operator-controlled parts are stored.
type builtinRecord struct {
	Installed bool              `json:"installed"`
	Enabled   bool              `json:"enabled"`
	Settings  map[string]string `json:"settings,omitempty"`
}

// registerBuiltins adds the compiled-in modules to the host. It runs at
// construction time, after the persisted state has been loaded.
func (h *Host) registerBuiltins(items []Builtin) error {
	for _, item := range items {
		if item == nil {
			continue
		}
		manifest := item.Manifest()
		manifest.Builtin = true
		if err := validateBuiltinManifest(manifest); err != nil {
			return fmt.Errorf("builtin module %q: %w", manifest.Name, err)
		}
		if _, exists := h.builtins[manifest.Name]; exists {
			return fmt.Errorf("builtin module %q is registered twice", manifest.Name)
		}
		if existing, ok := h.modules[manifest.Name]; ok && !existing.builtin {
			return fmt.Errorf("builtin module %q conflicts with an installed module", manifest.Name)
		}
		record, hasRecord := h.builtinRecords[manifest.Name]
		installed, enabled := true, true
		var settings map[string]string
		if hasRecord {
			installed, enabled, settings = record.Installed, record.Enabled, record.Settings
		}
		if manifest.Mandatory {
			installed, enabled = true, true
		}
		h.builtins[manifest.Name] = item
		h.modules[manifest.Name] = &module{
			manifest:    manifest,
			builtin:     true,
			installed:   installed,
			enabled:     enabled && installed,
			installedAt: time.Now().UTC(),
			settings:    settings,
		}
	}
	return h.validateBuiltinDependencies()
}

// validateBuiltinDependencies catches a misspelled dependency of a compiled-in
// module at startup instead of at the first install or uninstall.
func (h *Host) validateBuiltinDependencies() error {
	for name, item := range h.modules {
		if !item.builtin {
			continue
		}
		for _, dependency := range item.manifest.Dependencies {
			if _, ok := h.modules[dependency]; !ok {
				return fmt.Errorf("builtin module %q depends on unknown module %q", name, dependency)
			}
		}
	}
	return nil
}

// BuiltinAvailable reports whether a builtin module is installed and enabled.
// The mount gate uses it so disabling or uninstalling a builtin stops serving
// its routes without unloading the process.
func (h *Host) BuiltinAvailable(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	return ok && item.builtin && item.installed && item.enabled
}

// MountBuiltins mounts the HTTP routes of every registered builtin module. Each
// group must already carry the middleware of its level; the host adds an
// availability gate so disabling or uninstalling a builtin stops serving it.
func (h *Host) MountBuiltins(points MountPoints) {
	h.mu.Lock()
	names := make([]string, 0, len(h.builtins))
	for name := range h.builtins {
		names = append(names, name)
	}
	h.mu.Unlock()
	slices.Sort(names)
	for _, name := range names {
		h.mu.Lock()
		item := h.builtins[name]
		h.mu.Unlock()
		router, ok := item.(BuiltinRouter)
		if !ok {
			continue
		}
		router.Mount(MountPoints{
			Public:         h.gate(points.Public, name),
			Local:          h.gate(points.Local, name),
			Proxy:          h.gate(points.Proxy, name),
			WebSocket:      h.gate(points.WebSocket, name),
			Setup:          h.gate(points.Setup, name),
			LocalWebSocket: h.gate(points.LocalWebSocket, name),
			Root:           h.gate(points.Root, name),
		})
	}
}

// gate wraps a router group with the availability check of one builtin module.
// A nil group stays nil, so a module can tell which levels the caller exposes.
func (h *Host) gate(r *gin.RouterGroup, name string) *gin.RouterGroup {
	if r == nil {
		return nil
	}
	return r.Group("", func(c *gin.Context) {
		if !h.BuiltinAvailable(name) {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"message": "module is not available"})
			return
		}
		c.Next()
	})
}

// builtinActioner returns the in-process handler of an installed and enabled
// builtin module.
func (h *Host) builtinActioner(name string) (BuiltinActioner, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	if !ok || !item.builtin || !item.installed || !item.enabled {
		return nil, false
	}
	actioner, ok := h.builtins[name].(BuiltinActioner)
	return actioner, ok
}

// isBuiltin reports whether name belongs to a builtin module.
func (h *Host) isBuiltin(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.modules[name]
	return ok && item.builtin
}

// validateBuiltinManifest applies the artifact manifest rules to a builtin
// module. A builtin has no executable and no checksum, so those two fields are
// filled with a placeholder before the shared validation runs.
func validateBuiltinManifest(manifest agentapi.ModuleManifest) error {
	if !manifest.Builtin {
		return errors.New("builtin module manifest must declare builtin")
	}
	if len(manifest.Features) > 0 && !declaresUIPermission(manifest.Permissions) {
		return errors.New("a builtin module with feature flags must declare the ui permission")
	}
	normalized := manifest
	normalized.Entry = "builtin"
	normalized.SHA256 = strings.Repeat("0", 64)
	return validateManifest(normalized)
}

// declaresUIPermission reports whether the permission list grants ui access.
func declaresUIPermission(permissions []string) bool {
	for _, permission := range permissions {
		if permission == "ui" || permission == "*" {
			return true
		}
	}
	return false
}

// checkDependenciesLocked verifies that every hard dependency of a manifest is
// installed and enabled. The caller holds h.mu.
func (h *Host) checkDependenciesLocked(manifest agentapi.ModuleManifest) error {
	for _, dependency := range manifest.Dependencies {
		item, ok := h.modules[dependency]
		if !ok || !item.installed || !item.enabled {
			return fmt.Errorf("module %q requires module %q", manifest.Name, dependency)
		}
	}
	return nil
}

// enabledDependentsLocked lists the installed and enabled modules that declare
// a hard dependency on name. The caller holds h.mu. Disabling a module checks
// this list, because only an active dependent would break immediately.
func (h *Host) enabledDependentsLocked(name string) []string {
	dependents := make([]string, 0)
	for other, item := range h.modules {
		if other == name || !item.installed || !item.enabled {
			continue
		}
		if slices.Contains(item.manifest.Dependencies, name) {
			dependents = append(dependents, other)
		}
	}
	slices.Sort(dependents)
	return dependents
}

// installedDependentsLocked lists every installed module that declares a hard
// dependency on name, enabled or not. Uninstalling a module checks this list,
// because a disabled dependent would be left broken. The caller holds h.mu.
func (h *Host) installedDependentsLocked(name string) []string {
	dependents := make([]string, 0)
	for other, item := range h.modules {
		if other == name || !item.installed {
			continue
		}
		if slices.Contains(item.manifest.Dependencies, name) {
			dependents = append(dependents, other)
		}
	}
	slices.Sort(dependents)
	return dependents
}

// dependencyError renders the list of modules that block an uninstall.
func dependencyError(name string, dependents []string) error {
	return fmt.Errorf("%w: %s is required by %s", ErrDependents, name, strings.Join(dependents, ", "))
}
