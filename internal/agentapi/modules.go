package agentapi

import (
	"encoding/json"
	"reflect"
	"time"
)

const (
	PathModules         = APIPrefix + "/modules"
	PathModuleInstall   = APIPrefix + "/modules/install"
	PathModuleDisable   = APIPrefix + "/modules/disable"
	PathModuleUninstall = APIPrefix + "/modules/uninstall"
	PathModuleCollect   = APIPrefix + "/modules/collect"
	PathModuleWS        = APIPrefix + "/modules/ws"
	PathModuleAction    = APIPrefix + "/modules/action"
	PathModuleRestart   = APIPrefix + "/modules/restart"
	PathModuleRollback  = APIPrefix + "/modules/rollback"
	PathModuleSettings  = APIPrefix + "/modules/settings"
)

// CapabilityModules advertises the optional collector-module host.
const CapabilityModules = "modules"

// ModuleRoute describes an HTTP route registered by an HTTP module.
type ModuleRoute struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// ModuleLegacyRoute lets a module claim an existing API prefix so the core can
// retire the built-in handler without changing the frontend. Matching is by
// path prefix; the module receives the original request path.
type ModuleLegacyRoute struct {
	Prefix string `json:"prefix"`
}

// ModuleMenu describes a frontend page contributed by a module.
type ModuleMenu struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Icon  string `json:"icon,omitempty"`
}

// ModuleSetting describes one configurable value of a module. The core stores
// the user value and exports it to the module process as an environment
// variable, so a module never needs access to the core's configuration.
type ModuleSetting struct {
	Key         string   `json:"key"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type"`
	Default     string   `json:"default,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// ModuleManifest is the signed description of one module artifact.
type ModuleManifest struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	APIVersion  string `json:"api_version"`
	GOOS        string `json:"goos"`
	GOARCH      string `json:"goarch"`
	Entry       string `json:"entry"`
	SHA256      string `json:"sha256"`
	Kind        string `json:"kind,omitempty"`    // agent, controller, both
	Runtime     string `json:"runtime,omitempty"` // action, collect, duplex, http, worker, daemon
	// Builtin marks a module compiled into the core instead of shipped as a
	// signed artifact. A builtin runs in-process and has no entry executable.
	Builtin bool `json:"builtin,omitempty"`
	// Mandatory marks a module the operator cannot uninstall. Only a builtin
	// module may be mandatory.
	Mandatory bool `json:"mandatory,omitempty"`
	// Workers overrides the module worker pool size. Zero keeps the host default.
	Workers      int                 `json:"workers,omitempty"`
	Routes       []ModuleRoute       `json:"routes,omitempty"`
	LegacyRoutes []ModuleLegacyRoute `json:"legacy_routes,omitempty"`
	Menu         []ModuleMenu        `json:"menu,omitempty"`
	Settings     []ModuleSetting     `json:"settings,omitempty"`
	Migrations   []string            `json:"migrations,omitempty"`
	Permissions  []string            `json:"permissions,omitempty"`
	Features     []string            `json:"features,omitempty"`
	Dependencies []string            `json:"dependencies,omitempty"`
	// Provides lists capability names the module exposes to other modules.
	Provides []string `json:"provides,omitempty"`
	// Capabilities lists capability names the module needs at run time. Unlike
	// Dependencies, a missing capability disables a feature instead of
	// blocking installation.
	Capabilities []string `json:"capabilities,omitempty"`
	// CapabilityScopes narrows where a capability dependency must be
	// satisfied: "local" on this core, "node" on the selected node. A missing
	// entry means either side satisfies it.
	CapabilityScopes map[string]string `json:"capability_scopes,omitempty"`
	// Pages lists the frontend route prefixes this module owns. The frontend
	// gates those pages on the module's installed and enabled state instead of
	// keeping its own feature-to-route map.
	Pages []string          `json:"pages,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
}

// ModuleState is the public lifecycle state of the installed module.
type ModuleState struct {
	Name             string              `json:"name"`
	Version          string              `json:"version,omitempty"`
	Description      string              `json:"description,omitempty"`
	APIVersion       string              `json:"api_version,omitempty"`
	Installed        bool                `json:"installed"`
	Enabled          bool                `json:"enabled"`
	Active           bool                `json:"active"`
	SHA256           string              `json:"sha256,omitempty"`
	Entry            string              `json:"entry,omitempty"`
	InstalledAt      *time.Time          `json:"installed_at,omitempty"`
	LastCollected    *time.Time          `json:"last_collected_at,omitempty"`
	LastError        string              `json:"last_error,omitempty"`
	Kind             string              `json:"kind,omitempty"`
	Runtime          string              `json:"runtime,omitempty"`
	Builtin          bool                `json:"builtin,omitempty"`
	Mandatory        bool                `json:"mandatory,omitempty"`
	Workers          int                 `json:"workers,omitempty"`
	Routes           []ModuleRoute       `json:"routes,omitempty"`
	LegacyRoutes     []ModuleLegacyRoute `json:"legacy_routes,omitempty"`
	Menu             []ModuleMenu        `json:"menu,omitempty"`
	Settings         []ModuleSetting     `json:"settings,omitempty"`
	Migrations       []string            `json:"migrations,omitempty"`
	Permissions      []string            `json:"permissions,omitempty"`
	Features         []string            `json:"features,omitempty"`
	Dependencies     []string            `json:"dependencies,omitempty"`
	Provides         []string            `json:"provides,omitempty"`
	Capabilities     []string            `json:"capabilities,omitempty"`
	CapabilityScopes map[string]string   `json:"capability_scopes,omitempty"`
	Pages            []string            `json:"pages,omitempty"`
	Health           string              `json:"health,omitempty"`
	Env              map[string]string   `json:"env,omitempty"`
}

// ModuleSettingsPayload is the settings schema and the effective values.
type ModuleSettingsPayload struct {
	Settings []ModuleSetting   `json:"settings"`
	Values   map[string]string `json:"values"`
}

// ModuleSettingsRequest updates the values of one module.
type ModuleSettingsRequest struct {
	Name   string            `json:"name"`
	Values map[string]string `json:"values"`
}

// ModuleInstallRequest carries the raw manifest bytes, their Ed25519 signature,
// and the artifact bytes. Manifest and Signature are base64 because the
// signature covers the exact JSON sent by the controller.
type ModuleInstallRequest struct {
	Manifest  string `json:"manifest"`
	Signature string `json:"signature"`
	Artifact  string `json:"artifact"`
}

// ModuleDisableRequest removes an installed module. Cascade also removes the
// enabled modules that depend on it.
type ModuleDisableRequest struct {
	Name    string `json:"name"`
	Cascade bool   `json:"cascade,omitempty"`
}

// ModuleCollectRequest asks the agent to execute the active collector module.
type ModuleCollectRequest struct {
	Name    string   `json:"name"`
	Include []string `json:"include,omitempty"`
	Targets []Target `json:"targets,omitempty"`
}

// Target is one proxy target to probe from the agent.
type Target struct {
	Key    string `json:"key"`
	Host   string `json:"host"`
	Port   string `json:"port"`
	Scheme string `json:"scheme,omitempty"`
}

// ModuleCollectResponse returns the collector's raw JSON snapshot.
type ModuleCollectResponse struct {
	Name        string          `json:"name"`
	Version     string          `json:"version,omitempty"`
	CollectedAt time.Time       `json:"collected_at"`
	Data        json.RawMessage `json:"data"`
}

// ModuleActionRequest executes one bounded action in an installed module.
type ModuleActionRequest struct {
	Module    string         `json:"module"`
	Action    string         `json:"action"`
	Params    map[string]any `json:"params,omitempty"`
	Sensitive bool           `json:"sensitive,omitempty"`
}

// SameContract reports whether an installed module state already describes the
// manifest's declared contract. Identity, version and the artifact checksum are
// compared separately, because they have their own update paths.
func SameContract(state ModuleState, manifest ModuleManifest) bool {
	return state.APIVersion == manifest.APIVersion &&
		state.Runtime == manifest.Runtime &&
		state.Builtin == manifest.Builtin &&
		state.Mandatory == manifest.Mandatory &&
		reflect.DeepEqual(state.Routes, manifest.Routes) &&
		reflect.DeepEqual(state.LegacyRoutes, manifest.LegacyRoutes) &&
		reflect.DeepEqual(state.Menu, manifest.Menu) &&
		reflect.DeepEqual(state.Settings, manifest.Settings) &&
		reflect.DeepEqual(state.Permissions, manifest.Permissions) &&
		reflect.DeepEqual(state.Features, manifest.Features) &&
		reflect.DeepEqual(state.Dependencies, manifest.Dependencies) &&
		reflect.DeepEqual(state.Provides, manifest.Provides) &&
		reflect.DeepEqual(state.Capabilities, manifest.Capabilities) &&
		reflect.DeepEqual(state.CapabilityScopes, manifest.CapabilityScopes) &&
		reflect.DeepEqual(state.Pages, manifest.Pages) &&
		state.Workers == manifest.Workers
}

// ModuleStreamStart is the typed first line an artifact answers a streaming
// action with. A start line with Stream true is followed by raw body bytes
// until EOF; every other start line is a complete buffered answer whose body
// the dispatcher writes like the http action envelope.
type ModuleStreamStart struct {
	Stream      bool              `json:"stream,omitempty"`
	Status      int               `json:"status"`
	ContentType string            `json:"content_type,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	Base64      bool              `json:"base64,omitempty"`
}
