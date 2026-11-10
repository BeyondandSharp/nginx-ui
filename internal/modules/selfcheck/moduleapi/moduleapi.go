// Package moduleapi implements the selfcheck controller artifact. It runs the
// in-process self-check task set that used to be compiled into the core, so a
// full node can serve the regular self-check API through an external module.
//
// The package links the core self-check implementation (internal/self_check),
// its settings and the standard library only. It does not import Gin or the
// router: the artifact answers the worker protocol with plain values and the
// core performs the HTTP exchange. The two surfaces that must stay core-owned
// are not part of this package: the first-run setup routes live in the router
// and the runtime-node fallback lives in internal/modules/selfcheck.
package moduleapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/self_check"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/uozi-tech/cosy"
)

// ConfigPathEnv carries the core configuration path. internal/self_check reads
// settings.NginxSettings and settings.NginxLogSettings, so the artifact loads
// the same app.ini the core started with. The installer in
// api/plugins/bundled_controller.go exports it in the manifest environment.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

const (
	// SelfCheckPath is the regular self-check API endpoint.
	SelfCheckPath = "/api/self_check"
	// TimeoutPath is the deliberate minute-long probe the page uses to test
	// the request timeout configuration.
	TimeoutPath = "/api/self_check/timeout"
	// FixPathPrefix and FixPathSuffix bracket POST /api/self_check/<name>/fix.
	FixPathPrefix = "/api/self_check/"
	FixPathSuffix = "/fix"
	// JSONContentType keeps the content type the in-core handlers produced.
	JSONContentType = "application/json; charset=utf-8"
	// DefaultTimeoutDelay mirrors the one-minute sleep of the removed in-core
	// timeout handler.
	DefaultTimeoutDelay = time.Minute
)

// Params is the HTTP action payload the core dispatches to the module.
type Params = modulekit.Params

// Response is one HTTP result. The artifact worker turns it into the typed
// response envelope the core understands.
type Response = modulekit.Response

// Server answers the self-check HTTP action. The timeout delay is a field so a
// test does not have to wait a minute.
type Server struct {
	timeoutDelay time.Duration
}

// New returns a server that mirrors the in-core handlers.
func New() *Server {
	return &Server{timeoutDelay: DefaultTimeoutDelay}
}

// Serve routes one HTTP action. Unknown paths answer 404 so a misrouted
// request never looks successful.
func (s *Server) Serve(ctx context.Context, params Params) Response {
	method := strings.ToUpper(params.Method)
	path := strings.TrimSuffix(params.Path, "/")

	switch {
	case method == http.MethodGet && path == SelfCheckPath:
		body, err := json.Marshal(self_check.Run())
		if err != nil {
			return errorResponse(err)
		}
		return Response{Status: http.StatusOK, ContentType: JSONContentType, Body: body}
	case method == http.MethodGet && path == TimeoutPath:
		select {
		case <-ctx.Done():
			return errorResponse(ctx.Err())
		case <-time.After(s.timeoutDelay):
			return modulekit.JSONResponse(http.StatusOK, map[string]any{"message": "ok"})
		}
	case method == http.MethodPost && strings.HasPrefix(path, FixPathPrefix) &&
		strings.HasSuffix(path, FixPathSuffix):
		name := strings.TrimSuffix(strings.TrimPrefix(path, FixPathPrefix), FixPathSuffix)
		if name == "" || strings.Contains(name, "/") {
			return modulekit.NotFoundResponse()
		}
		if err := self_check.AttemptFix(name); err != nil {
			return errorResponse(err)
		}
		// The in-core handler answered 204 No Content.
		return Response{Status: http.StatusNoContent, ContentType: JSONContentType}
	default:
		return modulekit.NotFoundResponse()
	}
}

// ServeWebSocket answers the probe WebSocket. The core upgrades the connection
// before it starts the process, so the artifact writes the same single frame
// the in-core handler sent and then waits for the peer to close. Reading stdin
// until EOF is how the gateway reports that the connection ended.
func ServeWebSocket(in io.Reader, out io.Writer) error {
	if _, err := fmt.Fprintln(out, `{"message":"ok"}`); err != nil {
		return err
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for scanner.Scan() {
		// The probe ignores client frames; draining them keeps the process
		// alive until the gateway closes the pipe.
	}
	return scanner.Err()
}

// prepareOnce keeps the settings and the task list initialization single-shot
// for a long-lived worker.
var prepareOnce sync.Once

// Prepare loads the core settings once from ConfigPathEnv and builds the
// in-process task list. A missing configuration path or file degrades to the
// zero-value settings instead of blocking the artifact: the checks still
// report their findings, and an unconfigured process can be diagnosed.
func Prepare() {
	prepareOnce.Do(func() {
		initSettingsFromEnv()
		self_check.Init()
	})
}

// initSettingsFromEnv loads app.ini when the host exported a readable path.
func initSettingsFromEnv() {
	path := strings.TrimSpace(os.Getenv(ConfigPathEnv))
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return
	}
	settings.Init(path)
}

// jsonResponse renders one JSON payload with an explicit status.

// errorResponse mirrors cosy.ErrHandler: a cosy error keeps its scope and code
// with a 500 status, and any other error answers the non-release shape.
func errorResponse(err error) Response {
	var cErr *cosy.Error
	if errors.As(err, &cErr) {
		return modulekit.JSONResponse(http.StatusInternalServerError, cErr)
	}
	return modulekit.JSONResponse(http.StatusInternalServerError, map[string]any{
		"code": http.StatusInternalServerError, "message": err.Error(),
	})
}

// ErrorResponse renders one error in the cosy shape with an explicit status.
