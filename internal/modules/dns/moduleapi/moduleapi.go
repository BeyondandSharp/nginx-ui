// Package moduleapi implements the dns controller artifact. It runs the DNS
// domain, record and DDNS management handlers that used to be compiled into the
// core inside the artifact process, so uninstalling the artifact removes that
// HTTP surface together with its files.
//
// The package is a transitional lift-and-shift: it links the core handler
// package and rebuilds the minimum core state those handlers read (settings,
// the process-wide GORM handle, the query layer, the in-memory cache and the
// Gin binding validators). It deliberately does not run migrations or boot any
// core service. The database is opened only after app.ini has been loaded and
// before the core models are registered, so cosy.InitDB auto-migrates nothing;
// the DNS domain storage provider is then registered through its no-migration
// entry point.
//
// The DNS-01 challenge actions (/api/dns/challenge/*) stay core-owned: they
// dispatch to the runtime dns-node executor and must keep working when the
// artifact is disabled or removed. The runtime-node CRUD fallback and the core
// DNS domain storage provider bootstrap stay in the core for the same reason.
//
// The artifact persists DDNS configuration, but the resident cron scheduler
// that runs the updates belongs to the core process. A DDNS change made through
// the artifact is picked up by the core on its next restart; the same
// limitation applies to the auto-backup artifact.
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
	dnsmodule "github.com/0xJacky/Nginx-UI/internal/modules/dns"
	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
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

// ConfigPathEnv carries the core configuration path. The DNS handlers read
// settings (the crypto secret and the database name) and the controller keeps
// that state in app.ini, so the installer exports its path in the manifest
// environment. The artifact resolves every value it needs from the same file,
// exactly like the core.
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
	// ReadOnlyToken reports a service token without write scope. The domain
	// handlers hide the preloaded provider credential from such a token, and
	// the secure-session gate on a write refuses it, exactly like the in-core
	// route.
	ReadOnlyToken bool `json:"read_only_token"`
	// User is the authenticated caller id. The controller has already applied
	// authentication and the session gates, and the DNS handlers do not read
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

// Server answers the DNS HTTP action through a Gin engine.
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
// DNS domain, record and DDNS handlers on a private Gin engine under /api. It
// does not run a migration or start a background service. The DNS-01 challenge
// handlers are not mounted: they stay core-owned.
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

	// The domain handlers prefer the storage provider, exactly like the core.
	// Register it on a broker owned by this process without a migration: the
	// core owns the schema and has already applied it. This keeps the domain
	// list filters and the secret encoding on the production provider path.
	broker := storage.NewBroker()
	if err := dnsstore.InitializeWithoutMigration(db, broker); err != nil {
		return nil, fmt.Errorf("DNS domain storage provider: %w", err)
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// The core recovers a handler panic and answers 500; a worker that died on
	// a panic would be restarted and lose the request instead.
	engine.Use(gin.Recovery())
	api := engine.Group("/api", readOnlyTokenContext())
	// InitRouter mounts only the domain, record and DDNS routes. The DNS-01
	// challenge routes are registered by the core router and stay core-owned.
	dnsmodule.InitRouter(api)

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
// action data. The domain handlers call internalmcp.IsReadOnlyServiceTokenRequest
// to decide whether a stored credential must be redacted, so the artifact has
// to answer it without the core's Gin context.
func readOnlyTokenContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(readOnlyTokenHeader) == "1" {
			c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
				Name: "dns", Scopes: []string{model.APITokenScopeRead},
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
