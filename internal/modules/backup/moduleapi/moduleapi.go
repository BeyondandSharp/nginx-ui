// Package moduleapi implements the backup controller artifact. It runs the
// backup archive download and the auto-backup configuration HTTP handlers that
// used to be compiled into the core inside the artifact process, so uninstalling
// the artifact removes that HTTP surface together with its files.
//
// The package is a transitional lift-and-shift: it links the core handler
// package and rebuilds the minimum core state those handlers read (settings,
// the process-wide GORM handle, the query layer, the in-memory cache and the
// Gin binding validators). It deliberately does not run migrations. The
// database is opened only after app.ini has been loaded and before the core
// models are registered, so cosy.InitDB auto-migrates nothing; the auto-backup
// storage provider is then registered through its no-migration entry point.
//
// Restore stays core-owned. POST /api/restore and POST /api/setup/restore
// replace the application database and files and restart the process through
// risefront, so the artifact never mounts them. PATCH /api/auto_backup/:id only
// un-deletes a soft-deleted auto-backup configuration, so it is safe here.
package moduleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modules/backup"
	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/validation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	cModel "github.com/uozi-tech/cosy/model"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

// ConfigPathEnv carries the core configuration path. The backup handlers read
// settings (nginx paths, the backup granted-access paths, the database name)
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

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
	// ReadOnlyToken reports a service token without write scope. The
	// auto-backup handlers hide stored S3 credentials from a service token, so
	// the artifact has to restore the same rule without the core's Gin context.
	ReadOnlyToken bool `json:"read_only_token"`
	// User is the authenticated caller id. The controller has already applied
	// authentication and the session gates, and the backup handlers do not read
	// the caller from the Gin context, so it is accepted for protocol parity
	// only.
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

// Server answers the backup HTTP action through a Gin engine.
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
// backup handlers on a private Gin engine under /api. It does not run a
// migration or start a background service. POST /api/restore and POST
// /api/setup/restore stay core-owned and are never mounted here.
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

	// The handlers prefer the storage provider, exactly like the core.
	// Register it on a broker owned by this process without a migration: the
	// core owns the schema and has already applied it. This keeps the list
	// filters, the versioned writes and the secret encoding on the production
	// provider path.
	broker := storage.NewBroker()
	if err := backupstore.InitializeWithoutMigration(db, broker); err != nil {
		return nil, fmt.Errorf("auto-backup storage provider: %w", err)
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// The core recovers a handler panic and answers 500; a worker that died on
	// a panic would be restarted and lose the request instead.
	engine.Use(gin.Recovery())
	api := engine.Group("/api", readOnlyTokenContext())
	// The restore handlers stay core-owned; only the archive download and the
	// auto-backup configuration API are mounted.
	backupmodule.InitArtifactRouter(api)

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

// readOnlyTokenContext restores the service-token rule the core forwards as
// action data. The handlers call internalmcp.IsServiceTokenRequest to decide
// whether stored S3 credentials must be redacted, so the artifact has to
// answer it without the core's Gin context.
func readOnlyTokenContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(readOnlyTokenHeader) == "1" {
			c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
				Name: "backup", Scopes: []string{model.APITokenScopeRead},
			})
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
