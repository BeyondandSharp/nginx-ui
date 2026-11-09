// Package moduleapi implements the nodes controller artifact. It runs the node
// and namespace management HTTP handlers that used to be compiled into the core
// inside the artifact process, so uninstalling the artifact removes that HTTP
// surface together with its files.
//
// The package is a transitional lift-and-shift: it links the core handler
// package and rebuilds the minimum core state those handlers read (settings,
// the process-wide GORM handle, the query layer, the in-memory cache and the
// Gin binding validators). It deliberately does not run migrations or boot any
// core service. The database is opened only after app.ini has been loaded and
// before the core models are registered, so cosy.InitDB auto-migrates nothing.
//
// The following stay core-owned and are not mounted here:
//   - the enabled-node WebSocket (GET /api/nodes/enabled), which reads the
//     core's in-process analytic node map;
//   - node transport, request authentication and the credential crypto helpers
//     (internal/nodeauth), which the core links like any other library;
//   - the analytic node status poller. The core forwards a read-only snapshot
//     with each dispatch so the list and detail responses keep the live status
//     the in-core handler rendered.
//
// The artifact also receives the verified node principal of a pairing upgrade
// and the selected runtime node id, because the handlers read those from the
// Gin context and the re-applied group middleware must see the same caller
// state the core already authenticated.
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
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	nodesmodule "github.com/0xJacky/Nginx-UI/internal/modules/nodes"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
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

// ConfigPathEnv carries the core configuration path. The nodes handlers read
// settings (the node secret and instance id, the crypto secret and the database
// name) and the controller keeps that state in app.ini, so the installer
// exports its path in the manifest environment. The artifact resolves every
// value it needs from the same file, exactly like the core.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// JSONContentType keeps the content type the in-core handlers produced.
const JSONContentType = "application/json; charset=utf-8"

// databaseBusyTimeout bounds how long the artifact waits for the core's own
// SQLite connection to release a lock. The two processes share one database
// file; without it a concurrent write would surface as "database is locked".
const databaseBusyTimeout = 10_000

// Params is the HTTP action payload the core dispatches to the module.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
	// ReadOnlyToken reports a service token without write scope. The core's
	// gates already refused such a token on every mutation and on every
	// administrator route; the rule is restored so the artifact's re-applied
	// middleware answers exactly like the in-core route.
	ReadOnlyToken bool `json:"read_only_token"`
	// VerifiedTwoFactor reports that the core already accepted the caller's
	// verified secure session (or a node principal's proxy proof). The node
	// secret reveal reads the marker RequireSecureSession set in the core
	// process, so Serve restores it here.
	VerifiedTwoFactor bool `json:"verified_two_factor,omitempty"`
	// NodeAuthMethod, NodeCredentialID, NodeControllerInstanceID,
	// NodeReplicatedFrom and NodeReplicated describe the node principal the
	// core authenticated. Only the legacy pairing upgrade reads it, because it
	// issues a controller credential to the caller that proved the shared
	// secret.
	NodeAuthMethod           string `json:"node_auth_method,omitempty"`
	NodeCredentialID         string `json:"node_credential_id,omitempty"`
	NodeControllerInstanceID string `json:"node_controller_instance_id,omitempty"`
	NodeReplicatedFrom       string `json:"node_replicated_from,omitempty"`
	NodeReplicated           bool   `json:"node_replicated,omitempty"`
	// RuntimeNodeID is the selected runtime node. Node management is
	// controller-local, but the namespace list scopes a runtime-node view to
	// the namespaces deployed to that node, so the id has to travel.
	RuntimeNodeID uint64 `json:"runtime_node_id,omitempty"`
	// NodeStatus is the core's live analytic node snapshot. The poller belongs
	// to the core process, so the artifact restores the snapshot to render the
	// same status the in-core handler did.
	NodeStatus json.RawMessage `json:"node_status,omitempty"`
	// User is the authenticated caller id. The controller has already applied
	// authentication and the session gates, and no nodes handler reads the
	// caller from the Gin context, so it is accepted for protocol parity only.
	// Restoring it would make the re-applied RequireSecureSession demand a
	// session header the artifact never receives.
	User uint64 `json:"user,omitempty"`
}

// Response is one HTTP result. The worker turns it into the typed envelope
// modulehttp.Write understands.
type Response struct {
	Status      int
	ContentType string
	Headers     map[string]string
	Body        []byte
	// SensitiveRequest and SensitiveResponse carry the audit redaction markers
	// a handler set. The core audit middleware records the request in the core
	// process, so the marker has to travel back with the answer.
	SensitiveRequest  bool
	SensitiveResponse bool
}

// ErrorResponse builds the cosy-shaped error the in-core handlers returned.
func ErrorResponse(status int, message string) Response {
	body, err := json.Marshal(map[string]string{"message": message})
	if err != nil {
		body = []byte(`{"message":"module error"}`)
	}
	return Response{Status: status, ContentType: JSONContentType, Body: body}
}

// artifactParamsKey carries the action payload into the middleware that
// rebuilds the caller context.
type artifactParamsKey struct{}

// auditFlagsKey carries the audit markers out of the Gin context. A handler
// runs after the response is written, so the flags are read in a middleware
// after the chain returns.
type auditFlagsKey struct{}

type auditFlags struct {
	request  bool
	response bool
}

// Server answers the nodes HTTP action through a Gin engine.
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
// node and namespace management handlers on a private Gin engine under /api. It
// does not run a migration or start a background service. The enabled-node
// WebSocket is not mounted: it stays core-owned.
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

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// The core recovers a handler panic and answers 500; a worker that died on
	// a panic would be restarted and lose the request instead.
	engine.Use(gin.Recovery())
	engine.Use(artifactContext(), sensitivityContext())
	api := engine.Group("/api")
	nodesmodule.InitRouter(api)
	// The reboot control is registered separately from the generic route audit
	// in the core; the artifact mounts it on the same private engine.
	nodesmodule.InitRebootRouter(api)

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

// artifactContext rebuilds the caller state the core authenticated and
// forwarded as action data. The group middleware the handlers carry runs again
// inside the artifact, so it must see the same node principal and verified
// session the core saw, and the two handlers that read caller state directly
// (the legacy pairing upgrade and the node secret reveal) must find it.
func artifactContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		params, _ := c.Request.Context().Value(artifactParamsKey{}).(Params)
		if params.ReadOnlyToken {
			c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
				Name: "nodes", Scopes: []string{model.APITokenScopeRead},
			})
		}
		if params.VerifiedTwoFactor {
			c.Set(middleware.SecureSessionVerifiedKey, true)
		}
		if params.NodeAuthMethod != "" {
			c.Set(nodeauth.GinPrincipalKey, &nodeauth.Principal{
				CredentialID:         params.NodeCredentialID,
				ControllerInstanceID: params.NodeControllerInstanceID,
				AuthMethod:           params.NodeAuthMethod,
				ReplicatedFrom:       params.NodeReplicatedFrom,
				Replicated:           params.NodeReplicated,
			})
		}
		if params.RuntimeNodeID != 0 {
			nodecontext.Set(c, &model.Node{
				Model: model.Model{ID: params.RuntimeNodeID},
				Kind:  model.NodeKindRuntime,
			})
		}
		if len(params.NodeStatus) > 0 {
			var snapshot analytic.TNodeMap
			if err := json.Unmarshal(params.NodeStatus, &snapshot); err == nil {
				analytic.ReplaceNodeMap(snapshot)
			}
		}
		c.Next()
	}
}

// sensitivityContext reads the audit redaction markers a handler set, after the
// handler chain has written its response. The core audit middleware records the
// request in the core process, so Serve returns the flags with the envelope.
func sensitivityContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		flags, _ := c.Request.Context().Value(auditFlagsKey{}).(*auditFlags)
		c.Next()
		if flags == nil {
			return
		}
		flags.request = audit.IsSensitiveRequest(c)
		flags.response = audit.IsSensitiveResponse(c)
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
	flags := &auditFlags{}
	ctx = context.WithValue(ctx, artifactParamsKey{}, params)
	ctx = context.WithValue(ctx, auditFlagsKey{}, flags)
	request := httptest.NewRequest(method, target, strings.NewReader(params.Body))
	request = request.WithContext(ctx)
	if params.Body != "" {
		request.Header.Set("Content-Type", JSONContentType)
	}

	recorder := httptest.NewRecorder()
	s.engine.ServeHTTP(recorder, request)
	response := responseFromRecorder(recorder)
	response.SensitiveRequest = flags.request
	response.SensitiveResponse = flags.response
	return response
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
