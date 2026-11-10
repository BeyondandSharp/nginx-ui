// Package moduleapi implements the runtime adapter used by the nginx-management
// controller artifact. It runs the site, stream, snippet, access-list,
// configuration, template, upstream and ingress read handlers that used to be
// compiled into the core inside the artifact process, so uninstalling the
// artifact removes the management HTTP surface together with its files.
//
// The package is a transitional lift-and-shift: it links the core handler
// packages and rebuilds the minimum core state those handlers read (settings,
// the process-wide GORM handle, the query layer, the in-memory cache and the
// Gin binding validators). It deliberately does not run a migration or start a
// cron job. The database is opened only after app.ini has been loaded and
// before the core models are registered, so cosy.InitDB auto-migrates nothing.
//
// The handlers also read the config-file index the core scanner maintains
// (site URLs and proxy targets, external upstream blocks, snippet usage), so
// the artifact performs one synchronous scan after the configuration is loaded.
// It does not start the file watcher or the periodic scan: a change made after
// the worker starts reaches the artifact's index when the worker restarts.
//
// The WebSocket routes (site navigation, HTTPS onboarding, upstream
// availability) and the in-memory state they expose stay core-owned, as does
// the ingress apply queue. The core router keeps those routes and only
// dispatches the plain HTTP management routes here.
//
// The process bootstrap lives in Bootstrap. The controller artifact calls it
// through New with the controller database, and the node module calls it
// through internal/modules/nginxmanagement/nodeserver with the node database,
// so both modes share one route table and one bootstrap order.
package moduleapi

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/moduleapiserver"
	"github.com/gin-gonic/gin"
)

// ConfigPathEnv carries the core configuration path. The management handlers
// read settings (nginx paths, the database name, the upstream check policy)
// and the controller keeps that state in app.ini, so the installer exports its
// path in the manifest environment. The artifact resolves every value it needs
// from the same file, exactly like the core.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// JSONContentType keeps the content type the in-core handlers produced.
const JSONContentType = "application/json; charset=utf-8"

// readOnlyTokenHeader is internal to the artifact: the worker action carries
// the service-token rule as data, and Serve marks the reconstructed Gin
// context with this header before the engine handles it.
const readOnlyTokenHeader = "X-Nginx-UI-Module-Read-Only"

// userHeader is internal to the artifact: the worker action carries the
// authenticated caller id, and Serve marks the reconstructed Gin context with
// it. The handlers resolve the caller through middleware.CurrentUser, which
// reads the "user" key, so the artifact has to restore the same value the core
// middleware would have set.
const userHeader = "X-Nginx-UI-Module-User"

// Params is the HTTP action payload the core dispatches to the module.
type Params = moduleapiserver.Params

// Response is one HTTP result. The worker turns it into the typed envelope
// modulehttp.Write understands.
type Response = moduleapiserver.Response

// ErrorResponse renders the cosy-shaped error the in-core handlers returned.
func ErrorResponse(status int, message string) Response {
	return moduleapiserver.ErrorResponse(status, message)
}

// Server answers the management HTTP action through a Gin engine.
type Server struct {
	engine *gin.Engine
}

// NewFromEnv builds the controller artifact server from the installer-exported
// configuration path. A missing path answers an error so the worker can report
// 503 instead of crashing.
func NewFromEnv() (*Server, error) {
	return New(os.Getenv(ConfigPathEnv))
}

// New loads the core configuration and the existing controller database, then
// mounts the controller management handlers on a private Gin engine under
// /api. It does not run a migration, start a watcher or boot a core service.
func New(configPath string) (*Server, error) {
	if err := validateConfigPath(configPath); err != nil {
		return nil, err
	}
	return Bootstrap(BootstrapOptions{
		Mode:              ControllerDatabase,
		ConfigPath:        configPath,
		Mount:             mountControllerRoutes,
		DatabaseInitError: "core database init failed",
	})
}

// validateConfigPath reproduces the controller artifact's configuration checks
// before the settings loader runs.
func validateConfigPath(configPath string) error {
	if strings.TrimSpace(configPath) == "" {
		return fmt.Errorf("%s is not set", ConfigPathEnv)
	}
	info, err := os.Stat(configPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", ConfigPathEnv, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s names a directory", ConfigPathEnv)
	}
	return nil
}

// Serve routes one HTTP action through the private engine. Unknown paths are
// answered by the engine's 404, and the result keeps the status, headers and
// bytes the in-core handler produced.
func (s *Server) Serve(ctx context.Context, params Params) Response {
	return moduleapiserver.Serve(s.engine, ctx, params)
}
