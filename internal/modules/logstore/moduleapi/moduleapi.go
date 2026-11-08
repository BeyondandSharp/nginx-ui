// Package moduleapi implements the log-store daemon artifact. It runs the nginx
// log parser, indexer, searcher, analytics service and incremental indexing
// scheduler that used to be compiled into the core, together with the
// log-management HTTP handlers that query them.
//
// The package is a lift-and-shift with one essential difference from the
// request-scoped artifacts: it is a resident process. The core starts it when
// the module is installed and enabled, serves the daemon action protocol over a
// unix socket, and stops it on disable or uninstall. The core no longer starts
// the log service at boot and no longer schedules the incremental job in its own
// cron scheduler, so only this process owns them.
//
// It links the core handler package and rebuilds the minimum core state those
// handlers read (settings, the process-wide GORM handle, the query layer, the
// in-memory cache and the Gin binding validators). Like the other artifact
// modules it deliberately does not run migrations: the database is opened only
// after app.ini has been loaded and before the core models are registered, so
// cosy.InitDB auto-migrates nothing.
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
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modules/logcollect"
	logapi "github.com/0xJacky/Nginx-UI/internal/modules/logmanagement/logapi"
	nginxlog "github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
	"github.com/0xJacky/Nginx-UI/internal/validation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/go-co-op/gocron/v2"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
	cModel "github.com/uozi-tech/cosy/model"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

// ConfigPathEnv carries the core configuration path. The log handlers and the
// indexer read settings (nginx paths, the log whitelist, the index path, the
// database name), so the installer exports its path in the manifest environment.
// The artifact resolves every value from the same file, exactly like the core.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// JSONContentType keeps the content type the in-core handlers produced.
const JSONContentType = "application/json; charset=utf-8"

// databaseBusyTimeout bounds how long the artifact waits for the core's own
// SQLite connection to release a lock. The two processes share one database
// file; without it a concurrent write would surface as "database is locked".
const databaseBusyTimeout = 10_000

// configRescanInterval mirrors the core config scanner's periodic sweep. The
// daemon discovers its own log paths, so it has to rescan them on the same
// cadence the core used when the service lived in its process.
const configRescanInterval = 5 * time.Minute

// readOnlyTokenHeader and userHeader are internal to the artifact: the daemon
// action carries the service-token rule and the caller id as data, and Serve
// marks the reconstructed Gin context with these headers before the engine
// handles the request.
const (
	readOnlyTokenHeader = "X-Nginx-UI-Module-Read-Only"
	userHeader          = "X-Nginx-UI-Module-User"
)

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
	// ReadOnlyToken reports a service token without write scope.
	ReadOnlyToken bool `json:"read_only_token"`
	// User is the authenticated caller id. The daemon handlers do not resolve
	// the caller today, but the dispatcher forwards it for protocol parity with
	// the other controller artifacts.
	User uint64 `json:"user,omitempty"`
}

// Response is one HTTP result. The daemon turns it into the typed envelope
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

// Options tunes the resident services. The zero value runs everything the
// production daemon runs; the request-level tests disable the background jobs
// so they do not race a scan or an index build.
type Options struct {
	// DisableScheduler skips the incremental indexing job. The daemon owns the
	// only scheduler in the deployment, so production must leave this false.
	DisableScheduler bool
	// DisableConfigScan skips the initial nginx configuration scan. Production
	// runs it so the daemon discovers the same access_log/error_log paths the
	// core used to hand it.
	DisableConfigScan bool
}

// Server answers the daemon action through a private Gin engine and owns the
// resident log services and their scheduler.
type Server struct {
	engine  *gin.Engine
	cancel  context.CancelFunc
	sched   gocron.Scheduler
	closeMu sync.Mutex
	closed  bool
}

// NewFromEnv builds the artifact server from the installer-exported
// configuration path. A missing path is a start failure, which the host reports
// with the daemon stderr buffer.
func NewFromEnv() (*Server, error) {
	return New(os.Getenv(ConfigPathEnv))
}

// New loads the core configuration and the existing database, starts the log
// services and their scheduler, then mounts the log handlers on a private Gin
// engine under /api. It does not run a migration.
func New(configPath string) (*Server, error) {
	return NewWithOptions(configPath, Options{})
}

// NewWithOptions is New with the test knobs above.
func NewWithOptions(configPath string, opts Options) (*Server, error) {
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

	// The daemon's stdout is discarded by the host, while stderr is teed to the
	// core log. Point the GORM logger at stderr so database diagnostics are
	// visible instead of silently lost.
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

	// The daemon process owns its own log discovery. The core's config scanner
	// used to fill the registry this package reads; this process never gets
	// those callbacks, so one sweep at startup populates the discovered
	// access_log/error_log paths before the services seed their file manager.
	// The periodic rescan job below keeps them current.
	if !opts.DisableConfigScan {
		if err := cache.GetScanner().ScanAllConfigs(); err != nil {
			logger.Warnf("Log-store initial nginx config scan failed: %v", err)
		}
	}

	// The cancelable context is the lifetime of the services. The daemon's
	// signal handler cancels it through Close before the process exits.
	serviceCtx, cancel := context.WithCancel(context.Background())
	nginxlog.InitializeServices(serviceCtx)
	// The enable action is handled inside this process, so it must start and
	// stop services under the same process-scoped context.
	logapi.SetServiceContext(serviceCtx)

	server := &Server{cancel: cancel}
	if !opts.DisableScheduler {
		scheduler, err := gocron.NewScheduler()
		if err != nil {
			server.shutdownServices()
			return nil, fmt.Errorf("create log-store scheduler: %w", err)
		}
		// The incremental job is the only one the deployment runs: the core's
		// cron no longer registers it.
		if _, err := logcollect.SetupIncrementalIndexingJob(scheduler); err != nil {
			_ = scheduler.Shutdown()
			server.shutdownServices()
			return nil, fmt.Errorf("schedule incremental log indexing: %w", err)
		}
		// The core's config scanner used to keep the discovered log paths fresh
		// for the in-process services. This process owns the services now, so it
		// also owns the periodic rescan that registers newly declared
		// access_log/error_log paths. The interval matches the core scanner's
		// periodic sweep.
		if !opts.DisableConfigScan {
			if _, err := scheduler.NewJob(
				gocron.DurationJob(configRescanInterval),
				gocron.NewTask(rescanNginxConfigs),
				gocron.WithName("nginx_log_config_rescan"),
				gocron.WithSingletonMode(gocron.LimitModeWait),
			); err != nil {
				_ = scheduler.Shutdown()
				server.shutdownServices()
				return nil, fmt.Errorf("schedule nginx log config rescan: %w", err)
			}
		}
		scheduler.Start()
		server.sched = scheduler
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// The core recovers a handler panic and answers 500; a daemon that died on
	// a panic would take the log service down with it.
	engine.Use(gin.Recovery())
	api := engine.Group("/api", moduleContext())
	// The WebSocket routes, the public geo boundary route and the runtime-node
	// fallbacks stay core-owned and are not mounted here.
	logapi.InitArtifactRouter(api)
	server.engine = engine

	return server, nil
}

// rescanNginxConfigs runs one nginx configuration sweep. The nginx_log scan
// callback updates the durable log path registry, and the post-scan callback
// resolves the default access/error logs and prunes index metadata whose log
// group disappeared.
func rescanNginxConfigs() {
	if err := cache.GetScanner().ScanAllConfigs(); err != nil {
		logger.Warnf("Log-store periodic nginx config scan failed: %v", err)
	}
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
// data: the service-token rule and the authenticated caller.
func moduleContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(readOnlyTokenHeader) == "1" {
			c.Set(mcp.ServiceTokenPrincipalKey, &mcp.ServiceTokenPrincipal{
				Name: "log-store", Scopes: []string{model.APITokenScopeRead},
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

// ServicesInitialized reports whether the indexer and searcher are running in
// this process. The health endpoint exposes it so the host and its tests can
// tell a live service from a process that only bound the socket.
func (s *Server) ServicesInitialized() bool {
	return nginxlog.GetIndexer() != nil
}

// Close stops the scheduler and the services and cancels their context. It is
// idempotent and safe to call after a failed start.
func (s *Server) Close() error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.shutdownServices()
	return nil
}

// shutdownServices stops the background work in the order that leaves no job
// running against a stopped indexer.
func (s *Server) shutdownServices() {
	if s.sched != nil {
		_ = s.sched.Shutdown()
		s.sched = nil
	}
	nginxlog.StopServices()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// SchedulerRunning reports whether the incremental indexing scheduler is part
// of this daemon. The health endpoint exposes it for the same reason as
// ServicesInitialized.
func (s *Server) SchedulerRunning() bool {
	return s.sched != nil
}
