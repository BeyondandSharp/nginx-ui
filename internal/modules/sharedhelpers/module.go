// Package sharedhelpers exposes the compiled-in shared-function libraries as
// builtin modules. The code they wrap is linked into the core; the module
// entries exist so the module manager can list, enable, uninstall and install
// them like every other module.
package sharedhelpers

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
)

// Module is a builtin module that represents one shared helper library.
type Module struct {
	manifest agentapi.ModuleManifest
}

// New builds a builtin module description for one shared helper library.
func New(name, description string, features ...string) *Module {
	return &Module{manifest: agentapi.ModuleManifest{
		Name:        name,
		Description: description,
		Version:     "1.0.0",
		APIVersion:  "builtin.v1",
		Runtime:     "builtin",
		Builtin:     true,
		Permissions: []string{"ui"},
		Features:    features,
	}}
}

// Manifest returns the module description the host registers.
func (m *Module) Manifest() agentapi.ModuleManifest {
	return m.manifest
}

// All returns every shared helper module compiled into the core.
func All() []coremodules.Builtin {
	return []coremodules.Builtin{
		New("helper-strings",
			"Compiled-in string and byte helpers shared by the controller and its modules.",
			"FirstNonEmpty", "IsSpaceByte"),
		New("nginx-canonical-paths",
			"Symlink-aware canonical path helpers shared by the nginx configuration code.",
			"CanonicalPath", "SamePath"),
		New("transport-http-client",
			"Proxy-aware HTTP client shared by release, geolite, notification and OIDC code.",
			"NewHTTPClient"),
		New("module-kit-http",
			"Shared Params/Response types and JSON response helpers for artifacts.",
			"Params", "Response", "ErrorResponse", "JSONResponse", "NotFoundResponse"),
		New("module-api-server",
			"Shared Gin/GORM/settings helpers for controller artifacts that run core handlers.",
			"CoreDatabasePath", "ReadOnlyTokenContext", "Serve", "ErrorResponse"),
		New("module-artifact-worker",
			"Shared JSON-lines worker protocol for HTTP controller artifacts.",
			"Run", "Lazy", "Envelope"),
		New("websocket-core",
			"WebSocket upgrade defaults shared by the controller, builtin modules and artifacts.",
			"Upgrader", "Upgrade"),
		New("route-dispatch",
			"Runtime-versus-artifact route dispatch shared by the migrated HTTP routes.",
			"runtimeOrArtifact"),
		New("selfcheck-includes",
			"Shared nginx include checks and fixes used by the self-check module.",
			"Include checks (sites/streams/conf.d)", "Path checks"),
		New("ui-shared-helpers",
			"Frontend helper modules and composables bundled into the web UI.",
			"formatSocketAddress", "isRecord", "asRecord", "isPlainObject",
			"encodeBase64Url", "decodeBase64Url", "forceConfig",
			"useCopyToClipboard", "getAllNamespaces", "extractDomain",
			"extractSubdomain", "progressStrokeColor", "appendLogLine"),
	}
}
