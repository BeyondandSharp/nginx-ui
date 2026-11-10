// Package moduleapi implements the host-mode controller artifact. It runs the
// host setup wizard HTTP handlers that used to be compiled into the core inside
// the artifact process, so uninstalling the artifact removes the wizard API
// together with its files.
//
// The package is a transitional lift-and-shift: it links the core handler
// package and rebuilds the minimum core state those handlers read (settings,
// the in-memory cache and the Gin binding validators). It deliberately does not
// open the controller database, run a migration or boot any core service. No
// host setup handler reads a database record: the wizard only renders the
// snippet templates from the posted or saved settings, reads and writes SSH
// material on the local filesystem and opens outbound SSH sessions. The
// settings file is therefore the only core state the artifact needs, and it is
// loaded from the configuration path the installer exports.
//
// The SSH transport (internal/host/ssh), the setup rendering/verification
// service (internal/host/setup), the nginx host runner state
// (internal/nginx.ResetHostNginxState), the host settings fields and the SSH
// service-token policy stay core-owned. The artifact links them like any other
// library; it never owns or reconfigures them.
package moduleapi

import (
	"context"
	"fmt"
	"github.com/0xJacky/Nginx-UI/internal/moduleapiserver"
	"os"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modules/hostmode"
	"github.com/0xJacky/Nginx-UI/internal/validation"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
)

// ConfigPathEnv carries the core configuration path. The wizard handlers read
// the nginx and host settings (private key path, known_hosts path, host
// address/user and the nginx directories), so the installer exports the path
// in the manifest environment and the artifact resolves the same app.ini the
// core started with.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// JSONContentType keeps the content type the in-core handlers produced.
const JSONContentType = "application/json; charset=utf-8"

// verifiedTwoFactorHeader is internal to the artifact: the core dispatcher
// carries the caller's verified two-factor state as action data, and Serve
// marks the reconstructed Gin context with this header before the engine
// handles it.
const verifiedTwoFactorHeader = "X-Nginx-UI-Module-Verified-Two-Factor"

// Params is the HTTP action payload the core dispatches to the module. The
// dispatcher also carries a read-only service-token rule for the handlers that
// hide stored secrets; no host setup handler reads a service token, so the
// artifact does not decode or restore it.
type Params = moduleapiserver.Params

// Response is one HTTP result. The worker turns it into the typed envelope
// modulehttp.Write understands.
type Response = moduleapiserver.Response

// ErrorResponse builds the cosy-shaped error the in-core handlers returned.

// ErrorResponse renders the cosy-shaped error the in-core handlers returned.
func ErrorResponse(status int, message string) Response {
	return moduleapiserver.ErrorResponse(status, message)
}

// Server answers the host setup HTTP action through a Gin engine.
type Server struct {
	engine *gin.Engine
}

// NewFromEnv builds the artifact server from the installer-exported
// configuration path. A missing path answers an error so the worker can report
// 503 instead of crashing.
func NewFromEnv() (*Server, error) {
	return New(os.Getenv(ConfigPathEnv))
}

// New loads the core configuration, then mounts the host setup handlers on a
// private Gin engine under /api. It does not open the controller database or
// run a migration: no mounted handler reads a database record.
//
// The caller gates the builtin registration applied (RejectInDemo,
// RequireSecureSession and RequireVerifiedTwoFactorOrProxy) stay on the core
// route table in router/routers.go; they need the authenticated caller that
// only the core process has. The artifact restores the one piece of caller
// state a handler checks itself: the verified two-factor marker the public-key
// route consults for an unmanaged key path.
func New(configPath string) (*Server, error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, fmt.Errorf("%s is not set", ConfigPathEnv)
	}
	info, err := os.Stat(configPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ConfigPathEnv, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s names a directory", ConfigPathEnv)
	}

	// The wizard reads and writes only settings and local SSH material, so the
	// settings file is the complete initialization. The in-memory cache keeps
	// the core package initializers idempotent and the binding validators are
	// what cosy.BindAndValid uses on the request bodies.
	settings.Init(configPath)
	cache.InitInMemoryCache()
	validation.Init()

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// The core recovers a handler panic and answers 500; a worker that died on
	// a panic would be restarted and lose the request instead.
	engine.Use(gin.Recovery())
	api := engine.Group("/api", verifiedTwoFactorContext())
	// Only the host setup surface is mounted. Any other path is answered by the
	// engine's 404, so the artifact can never claim a route outside the wizard.
	hostmode.InitArtifactRouter(api.Group("host/setup"))

	return &Server{engine: engine}, nil
}

// verifiedTwoFactorContext restores the marker RequireSecureSession sets in the
// core process. The public-key handler calls
// middleware.VerifiedTwoFactorOrProxy for an unmanaged key path; without the
// marker the reconstructed context would refuse a request the core already
// verified, and a proxied child node would lose the controller's proof.
func verifiedTwoFactorContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(verifiedTwoFactorHeader) == "1" {
			c.Set(middleware.SecureSessionVerifiedKey, true)
		}
		c.Next()
	}
}

// Serve routes one HTTP action through the private engine. Unknown paths are
// answered by the engine's 404, and the result keeps the status, headers and
// bytes the in-core handler produced.
func (s *Server) Serve(ctx context.Context, params Params) Response {
	return moduleapiserver.Serve(s.engine, ctx, params)
}

// responseFromRecorder copies one recorded Gin response into the artifact
// envelope. Content-Type and Content-Length are derived from the envelope, so
// they are not repeated in Headers.
