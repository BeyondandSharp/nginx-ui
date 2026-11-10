package moduleapi

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/moduleapiserver"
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
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// databaseBusyTimeout bounds how long the artifact waits for another process
// to release a SQLite lock. The controller artifact shares the controller
// database file with the core; without it a concurrent write would surface as
// "database is locked".
const databaseBusyTimeout = 10_000

// DatabaseMode selects how Bootstrap opens the process database.
type DatabaseMode string

const (
	// ControllerDatabase opens the existing controller SQLite database through
	// cosy, exactly as the controller artifact always did. The file is never
	// created by this mode.
	ControllerDatabase DatabaseMode = "controller"
	// ExternalDatabase leaves the database handle to BootstrapOptions.OpenDatabase.
	// The node module uses it for the per-node database.
	ExternalDatabase DatabaseMode = "external"
)

// BootstrapOptions describes one artifact process. The controller artifact and
// the node module share the same bootstrap order and route table; they differ
// in the settings source, the database opener, the optional migration hook,
// the caller resolver and the mounted routes.
type BootstrapOptions struct {
	// Mode selects the database opener. The zero value is ControllerDatabase.
	Mode DatabaseMode
	// DatabasePath overrides the controller database file. An empty value
	// resolves it from the loaded settings, which is what the controller
	// artifact has always done.
	DatabasePath string
	// BusyTimeoutMS bounds the wait for a SQLite lock in controller mode. Zero
	// uses databaseBusyTimeout.
	BusyTimeoutMS int
	// ConfigPath is the app.ini path used when LoadSettings is nil.
	ConfigPath string
	// LoadSettings initialises process settings. When nil, settings.Init
	// loads ConfigPath. The node module supplies its own environment mapping.
	LoadSettings func() error
	// OpenDatabase opens the process database in ExternalDatabase mode.
	OpenDatabase func() (*gorm.DB, error)
	// PrepareDatabase runs after the database is open and before the process
	// GORM handle is bound. The node module uses it to AutoMigrate its models
	// and to check the recorded node key.
	PrepareDatabase func(*gorm.DB) error
	// ResolveUser maps an authenticated caller id to a user row. The controller
	// artifact keeps resolving the controller user; a node module has no users
	// table and supplies a synthetic caller.
	ResolveUser func(uint64) (*model.User, error)
	// Mount registers the handler routes on the /api group. When nil the
	// controller route set is mounted.
	Mount func(api *gin.RouterGroup)
	// DatabaseInitError is returned when the database opener yields no handle.
	// An empty value uses a generic message.
	DatabaseInitError string
}

// Bootstrap runs the shared artifact bootstrap: settings, cache, validation,
// the database, the process GORM handle, the one-shot configuration scan and
// the private Gin engine. It never runs a schema migration itself; a caller
// that owns the database schema passes PrepareDatabase.
func Bootstrap(options BootstrapOptions) (*Server, error) {
	if options.LoadSettings != nil {
		if err := options.LoadSettings(); err != nil {
			return nil, err
		}
	} else {
		settings.Init(options.ConfigPath)
	}

	cache.InitInMemoryCache()
	validation.Init()

	// The cosy GORM logger is built at package init time with a writer bound to
	// the process standard output, which is the worker protocol pipe. A
	// record-not-found or slow-query warning is prefixed with "\r\n", so the
	// first protocol line the core reads would be an empty line and every later
	// frame would be shifted. Point the logger at stderr before opening the
	// database, exactly where the other artifact logs belong.
	logger.DefaultGormLogger.Writer = log.New(os.Stderr, "\r\n", log.LstdFlags)

	db, err := openDatabase(options)
	if err != nil {
		return nil, err
	}
	if db == nil {
		message := options.DatabaseInitError
		if message == "" {
			message = "database init failed"
		}
		return nil, errors.New(message)
	}
	if options.PrepareDatabase != nil {
		if err := options.PrepareDatabase(db); err != nil {
			return nil, err
		}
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
	resolveUser := options.ResolveUser
	if resolveUser == nil {
		resolveUser = resolveControllerUser
	}
	api := engine.Group("/api", moduleContext(resolveUser))
	mount := options.Mount
	if mount == nil {
		mount = mountControllerRoutes
	}
	mount(api)

	return &Server{engine: engine}, nil
}

// openDatabase opens the process database for the selected mode.
func openDatabase(options BootstrapOptions) (*gorm.DB, error) {
	if options.Mode == ExternalDatabase {
		if options.OpenDatabase == nil {
			return nil, errors.New("external database mode requires OpenDatabase")
		}
		return options.OpenDatabase()
	}
	return openControllerDatabase(options.DatabasePath, options.BusyTimeoutMS)
}

// openControllerDatabase mirrors how the kernel resolves the database file: the
// directory of app.ini plus the configured database name. The settings must
// already be loaded.
func openControllerDatabase(databasePath string, busyTimeoutMS int) (*gorm.DB, error) {
	if strings.TrimSpace(databasePath) == "" {
		resolved, err := moduleapiserver.CoreDatabasePath()
		if err != nil {
			return nil, err
		}
		databasePath = resolved
	}
	if _, err := os.Stat(databasePath); err != nil {
		return nil, fmt.Errorf("core database %s is unavailable: %w", databasePath, err)
	}
	if busyTimeoutMS <= 0 {
		busyTimeoutMS = databaseBusyTimeout
	}
	dsn := fmt.Sprintf("%s?_busy_timeout=%d", databasePath, busyTimeoutMS)
	db := cosy.InitDB(sqlite.Open(dsn))
	if db == nil {
		return nil, errors.New("core database init failed")
	}
	return db, nil
}

// mountControllerRoutes registers the routes the controller artifact serves.
func mountControllerRoutes(api *gin.RouterGroup) {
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
}

// resolveControllerUser resolves the caller from the controller users table,
// which is what the in-core middleware did before the request was dispatched.
func resolveControllerUser(id uint64) (*model.User, error) {
	return query.User.Where(query.User.ID.Eq(id)).First()
}

// moduleContext restores the request-scoped state the core forwards as action
// data: the service-token rule and the authenticated caller. A user id that no
// longer resolves is rejected instead of letting a handler dereference a nil
// caller.
func moduleContext(resolveUser func(uint64) (*model.User, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(readOnlyTokenHeader) == "1" {
			c.Set(mcp.ServiceTokenPrincipalKey, &mcp.ServiceTokenPrincipal{
				Name: "nginx-management", Scopes: []string{model.APITokenScopeRead},
			})
		}
		if raw := strings.TrimSpace(c.GetHeader(userHeader)); raw != "" {
			id, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || id == 0 {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "invalid caller"})
				return
			}
			user, err := resolveUser(id)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "caller not found"})
				return
			}
			c.Set("user", user)
		}
		c.Next()
	}
}
