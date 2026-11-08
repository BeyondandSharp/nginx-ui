// Package moduleapi implements the nginx-management controller artifact. It
// runs the site, stream, snippet, access-list, configuration, template,
// upstream and ingress read handlers that used to be compiled into the core
// inside the artifact process, so uninstalling the artifact removes the
// management HTTP surface together with its files.
//
// The package is a transitional lift-and-shift: it links the core handler
// packages and rebuilds the minimum core state those handlers read (settings,
// the process-wide GORM handle, the query layer, the in-memory cache and the
// Gin binding validators). It deliberately does not run migrations or start a
// cron job. The database is opened only after app.ini has been loaded and
// before the core models are registered, so cosy.InitDB auto-migrates
// nothing.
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
package moduleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	accesslist "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/access_list"
	configapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/config"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/ingress"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/sites"
	snippetapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/snippet"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/streams"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/template"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/upstream"
	"github.com/0xJacky/Nginx-UI/internal/validation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
	cModel "github.com/uozi-tech/cosy/model"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

// ConfigPathEnv carries the core configuration path. The management handlers
// read settings (nginx paths, the database name, the upstream check policy)
// and the controller keeps that state in app.ini, so the installer exports its
// path in the manifest environment. The artifact resolves every value it needs
// from the same file, exactly like the core.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// JSONContentType keeps the content type the in-core handlers produced.
const JSONContentType = "application/json; charset=utf-8"

// databaseBusyTimeout bounds how long the artifact waits for the core's own
// SQLite connection to release a lock. The two processes share one database
// file; without it a concurrent write would surface as "database is locked".
const databaseBusyTimeout = 10_000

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
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
	// ReadOnlyToken reports a service token without write scope. The handlers
	// must keep hiding stored secrets, exactly like the in-core route.
	ReadOnlyToken bool `json:"read_only_token"`
	// User is the authenticated caller id. The controller has already applied
	// authentication and the session gates, but the management handlers read
	// the caller through middleware.CurrentUser, so the artifact restores the
	// user record before the request runs.
	User uint64 `json:"user,omitempty"`
}

// Response is one HTTP result. The worker turns it into the typed envelope
// modulehttp.Write understands.
type Response struct {
	Status      int
	ContentType string
	Headers     map[string]string
	Body        []byte
}

// ErrorResponse builds the cosy-shaped error the in-core handlers returned.
func ErrorResponse(status int, message string) Response {
	body, err := json.Marshal(map[string]string{"message": message})
	if err != nil {
		body = []byte(`{"message":"module error"}`)
	}
	return Response{Status: status, ContentType: JSONContentType, Body: body}
}

// Server answers the management HTTP action through a Gin engine.
type Server struct {
	engine *gin.Engine
}

// NewFromEnv builds the artifact server from the installer-exported
// configuration path. A missing path answers an error so the worker can report
// 503 instead of crashing.
func NewFromEnv() (*Server, error) {
	return New(os.Getenv(ConfigPathEnv))
}

// New loads the core configuration and the existing database, then mounts the
// management handlers on a private Gin engine under /api. It does not run a
// migration, start a watcher or boot a core service.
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

	// Order matters: settings first, then the database. The core models are
	// registered only after cosy.InitDB returns, so its AutoMigrate loop sees
	// an empty model set and the artifact applies no schema change.
	settings.Init(configPath)
	cache.InitInMemoryCache()
	validation.Init()

	// The cosy GORM logger is built at package init time with a writer bound to
	// the process standard output, which is the worker protocol pipe. A
	// record-not-found or slow-query warning is prefixed with "\r\n", so the
	// first protocol line the core reads would be an empty line and every later
	// frame would be shifted. Point the logger at stderr before opening the
	// database, exactly where the other artifact logs belong.
	logger.DefaultGormLogger.Writer = log.New(os.Stderr, "\r\n", log.LstdFlags)

	databasePath, err := coreDatabasePath()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(databasePath); err != nil {
		return nil, fmt.Errorf("core database %s is unavailable: %w", databasePath, err)
	}
	dsn := fmt.Sprintf("%s?_busy_timeout=%d", databasePath, databaseBusyTimeout)
	db := cosy.InitDB(sqlite.Open(dsn))
	if db == nil {
		return nil, errors.New("core database init failed")
	}
	model.Use(db)
	query.Init(db)
	cModel.RegisterModels(model.GenerateAllModel()...)
	cModel.ResolvedModels()

	// The handlers read the config-file index the core scanner normally
	// maintains: site URLs and proxy targets, the external upstream blocks and
	// the snippet include usage. One synchronous sweep after the settings and
	// model layer are ready fills those caches. The watcher and the periodic
	// scan stay in the core, so no background service starts in this process.
	if err := cache.GetScanner().ScanAllConfigs(); err != nil {
		logger.Warnf("Initial nginx-management config scan failed: %v", err)
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// The core recovers a handler panic and answers 500; a worker that died on
	// a panic would be restarted and lose the request instead.
	engine.Use(gin.Recovery())
	api := engine.Group("/api", moduleContext())
	// The WebSocket routes and the stateful core routes are deliberately not
	// mounted here: the core keeps them, and the artifact manifest does not
	// claim their prefixes beyond the HTTP surface it serves.
	sites.RegisterArtifactHTTP(api)
	streams.RegisterArtifactHTTP(api)
	snippetapi.RegisterArtifactHTTP(api)
	accesslist.RegisterArtifactHTTP(api)
	configapi.RegisterArtifactHTTP(api)
	template.RegisterArtifactHTTP(api)
	upstream.RegisterArtifactHTTP(api)
	ingress.RegisterArtifactHTTP(api)

	return &Server{engine: engine}, nil
}

// coreDatabasePath mirrors how the kernel resolves the database file: the
// directory of app.ini plus the configured database name.
func coreDatabasePath() (string, error) {
	name := strings.TrimSpace(settings.DatabaseSettings.GetName())
	if name == "" {
		return "", errors.New("database name is empty")
	}
	configPath := cSettings.ConfPath
	if strings.TrimSpace(configPath) == "" {
		return "", errors.New("core configuration path is empty")
	}
	return filepath.Join(filepath.Dir(configPath), name+".db"), nil
}

// moduleContext restores the request-scoped state the core forwards as action
// data: the service-token rule and the authenticated caller. A user id that no
// longer resolves is rejected instead of letting a handler dereference a nil
// caller.
func moduleContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(readOnlyTokenHeader) == "1" {
			c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
				Name: "nginx-management", Scopes: []string{model.APITokenScopeRead},
			})
		}
		if raw := strings.TrimSpace(c.GetHeader(userHeader)); raw != "" {
			id, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || id == 0 {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "invalid caller"})
				return
			}
			user, err := query.User.Where(query.User.ID.Eq(id)).First()
			if err != nil {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "caller not found"})
				return
			}
			c.Set("user", user)
		}
		c.Next()
	}
}

// Serve routes one HTTP action through the private engine. Unknown paths are
// answered by the engine's 404, and the result keeps the status, headers and
// bytes the in-core handler produced.
func (s *Server) Serve(ctx context.Context, params Params) Response {
	method := strings.ToUpper(strings.TrimSpace(params.Method))
	path := params.Path
	if method == "" || path == "" {
		return ErrorResponse(http.StatusBadRequest, "missing method or path")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	target := path
	if params.Query != "" {
		target += "?" + params.Query
	}
	request := httptest.NewRequest(method, target, strings.NewReader(params.Body))
	request = request.WithContext(ctx)
	if params.Body != "" {
		request.Header.Set("Content-Type", JSONContentType)
	}
	if params.ReadOnlyToken {
		request.Header.Set(readOnlyTokenHeader, "1")
	}
	if params.User != 0 {
		request.Header.Set(userHeader, strconv.FormatUint(params.User, 10))
	}

	recorder := httptest.NewRecorder()
	s.engine.ServeHTTP(recorder, request)
	return responseFromRecorder(recorder)
}

// responseFromRecorder copies one recorded Gin response into the artifact
// envelope. Content-Type and Content-Length are derived from the envelope, so
// they are not repeated in Headers.
func responseFromRecorder(recorder *httptest.ResponseRecorder) Response {
	contentType := recorder.Header().Get("Content-Type")
	if contentType == "" {
		contentType = JSONContentType
	}
	headers := make(map[string]string)
	for name, values := range recorder.Header() {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Type", "Content-Length":
			continue
		}
		headers[name] = strings.Join(values, ", ")
	}
	status := recorder.Code
	if status == 0 {
		status = http.StatusOK
	}
	return Response{
		Status:      status,
		ContentType: contentType,
		Headers:     headers,
		Body:        recorder.Body.Bytes(),
	}
}
