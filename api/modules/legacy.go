package modules

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/cache"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// claimCacheTTL bounds how long the controller trusts a remote node's legacy
// claims. Reading them asks every module for its state, so the cache keeps
// ordinary API traffic from paying that cost on every call.
const (
	claimCacheTTL      = 10 * time.Second
	localClaimCacheTTL = 2 * time.Second
)

type claimEntry struct {
	prefixes []string
	at       time.Time
}

var (
	claimCacheMu sync.Mutex
	claimCache   = map[uint64]claimEntry{}
)

// normalisePrefix returns the comparable form of a claimed prefix.
func normalisePrefix(prefix string) string {
	return strings.TrimRight(strings.TrimSpace(prefix), "/")
}

// legacyClaim reports whether path falls under one of the claimed prefixes.
func legacyClaim(routes []agentapi.ModuleLegacyRoute, path string) bool {
	for _, route := range routes {
		prefix := normalisePrefix(route.Prefix)
		if prefix == "" {
			continue
		}
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// routeClaim reports whether an exact module route matches the request.
func routeClaim(routes []agentapi.ModuleRoute, method, path string) bool {
	for _, route := range routes {
		if strings.EqualFold(route.Method, method) && strings.Trim(route.Path, "/") == path {
			return true
		}
	}
	return false
}

// legacyPrefixes returns the prefixes claimed by the installed modules of the
// selected node. Remote claims are cached briefly because reading them asks
// every module for its state.
func legacyPrefixes(c *gin.Context) []string {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nil
	}
	cacheKey := uint64(0)
	ttl := localClaimCacheTTL
	if node != nil {
		cacheKey = node.ID
		ttl = claimCacheTTL
	}
	claimCacheMu.Lock()
	entry, ok := claimCache[cacheKey]
	claimCacheMu.Unlock()
	if ok && time.Since(entry.at) < ttl {
		return entry.prefixes
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		return nil
	}
	prefixes := make([]string, 0)
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		for _, route := range module.LegacyRoutes {
			if prefix := normalisePrefix(route.Prefix); prefix != "" {
				prefixes = append(prefixes, prefix)
			}
		}
	}
	claimCacheMu.Lock()
	claimCache[cacheKey] = claimEntry{prefixes: prefixes, at: time.Now()}
	claimCacheMu.Unlock()
	return prefixes
}

// ResetClaimCache drops a cached claim list, for example after a module is
// installed or disabled.
func ResetClaimCache(nodeID uint64) {
	claimCacheMu.Lock()
	delete(claimCache, nodeID)
	claimCacheMu.Unlock()
}

func claimPath(prefixes []string, path string) bool {
	for _, prefix := range prefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// hasLegacyClaim reports whether any enabled module claims the path. It only
// reads registry metadata so the request body stays untouched for the
// built-in handler.
func hasLegacyClaim(c *gin.Context, path string) bool {
	return claimPath(legacyPrefixes(c), path)
}

// LegacyDispatch lets an enabled module take over requests for an existing API
// prefix before the built-in handler runs. A request no module claims falls
// through unchanged.
func LegacyDispatch() gin.HandlerFunc {
	return func(c *gin.Context) {
		// WebSocket upgrades keep their dedicated route until the module
		// gateway can tunnel duplex streams.
		if c.Request.Header.Get("Upgrade") != "" {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		if !hasLegacyClaim(c, path) {
			c.Next()
			return
		}
		if !dispatchToModule(c, path, true) {
			c.Next()
			return
		}
		c.Abort()
	}
}

// DispatchLegacy serves a request whose built-in handler has been removed. It
// is registered explicitly for a migrated prefix.
func DispatchLegacy(c *gin.Context) {
	if !dispatchToModule(c, c.Request.URL.Path, true) {
		c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
		return
	}
	c.Abort()
}

// publicForwardedHeaders are the caller headers a public controller callback
// needs. The state cookie proves the callback belongs to a login the same
// browser started, and Content-Type drives the request binding. Authorization
// is deliberately absent: the public login surface is unauthenticated, and an
// artifact must not receive credentials it never used.
var publicForwardedHeaders = []string{
	"Cookie", "Content-Type", "Accept", "User-Agent", "X-Forwarded-For", "X-Real-IP",
}

// publicRequestHeaders copies the forwarded headers of the caller without
// sharing its map.
func publicRequestHeaders(c *gin.Context) http.Header {
	headers := make(http.Header)
	for _, name := range publicForwardedHeaders {
		if values := c.Request.Header.Values(name); len(values) > 0 {
			headers[name] = append([]string(nil), values...)
		}
	}
	return headers
}

// DispatchPublicLegacy serves a public controller-artifact route that the core
// registers explicitly after moving its handler into the artifact. The route is
// unauthenticated by design: an identity provider redirects the browser back
// before a session exists, so the state cookie is the only credential.
//
// It is controller-local. A browser login callback belongs to the core that
// issued the state cookie, so the selected node is intentionally ignored: a
// runtime agent cannot host a controller artifact and tunneling the callback
// would strand the cookie on another host. A missing or disabled artifact
// answers 404; the core keeps no fallback handler for the public login surface.
func DispatchPublicLegacy(c *gin.Context) {
	path := c.Request.URL.Path
	modules, err := nodemodule.List(c.Request.Context(), nil, nil)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		if !legacyClaim(module.LegacyRoutes, path) {
			continue
		}
		allowed, permErr := nodemodule.Permission(c.Request.Context(), nil, nil, module.Name, "http")
		if permErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": permErr.Error()})
			return
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the http permission"})
			return
		}
		body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
		raw, runErr := nodemodule.Run(c.Request.Context(), nil, nil, module.Name, "http", map[string]any{
			"method": c.Request.Method, "path": path,
			"query": c.Request.URL.RawQuery, "body": string(body),
			"legacy": true,
			// The artifact rebuilds the Gin request, so the state cookie the
			// browser sent has to travel with the action.
			"headers": publicRequestHeaders(c),
		})
		if runErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": runErr.Error()})
			return
		}
		modulehttp.Write(c, raw)
		markModuleAuditSensitivity(c, raw)
		c.Abort()
		return
	}
	c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
}

// currentUserID returns the authenticated caller id of the request. The module
// worker cannot read the Gin context, and the management handlers resolve the
// caller through middleware.CurrentUser for the author recorded on writes and
// the identity used for node synchronization, so the dispatcher forwards the
// id as action data.
func currentUserID(c *gin.Context) uint64 {
	value, ok := c.Get("user")
	if !ok {
		return 0
	}
	user, ok := value.(*model.User)
	if !ok || user == nil {
		return 0
	}
	return user.ID
}

// dispatchToModule finds the claiming module and invokes it with HTTP
// semantics. It returns false when no module claims the request.
func dispatchToModule(c *gin.Context, path string, legacy bool) bool {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return true
	}
	return dispatchToModuleWith(c, path, legacy, node, client, nil)
}

// nodeAuthParams forwards the verified node principal. A migrated handler that
// reads it (the legacy pairing upgrade) must see the same identity the core
// authenticated, including the replication marker only node authentication can
// set.
func nodeAuthParams(c *gin.Context) map[string]any {
	value, ok := c.Get(nodeauth.GinPrincipalKey)
	if !ok {
		return nil
	}
	principal, ok := value.(*nodeauth.Principal)
	if !ok || principal == nil {
		return nil
	}
	return map[string]any{
		"node_auth_method":            principal.AuthMethod,
		"node_credential_id":          principal.CredentialID,
		"node_controller_instance_id": principal.ControllerInstanceID,
		"node_replicated_from":        principal.ReplicatedFrom,
		"node_replicated":             principal.Replicated,
	}
}

// runtimeNodeParams forwards the selected runtime node id. A controller-local
// artifact answers node management locally, but a namespaces view scopes itself
// to the runtime node the UI selected, so the id has to travel.
func runtimeNodeParams(c *gin.Context) map[string]any {
	node, ok := nodecontext.Node(c)
	if !ok || node == nil {
		return nil
	}
	return map[string]any{"runtime_node_id": node.ID}
}

// markModuleAuditSensitivity applies the audit redaction markers a migrated
// handler returned. The handler runs in the module process while the audit
// middleware records the request in this process, so without this step a node
// secret revealed through the artifact would be copied into audit storage.
func markModuleAuditSensitivity(c *gin.Context, raw []byte) {
	sensitiveRequest, sensitiveResponse := modulehttp.Sensitivity(raw)
	if sensitiveRequest {
		audit.MarkSensitiveRequest(c)
	}
	if sensitiveResponse {
		audit.MarkSensitiveResponse(c)
	}
}

// dispatchToModuleWith runs the claiming module found through an explicit
// target. A nil node is the controller-local module host, which the caller has
// already decided serves the request. extra carries route-specific action data.
func dispatchToModuleWith(c *gin.Context, path string, legacy bool,
	node *model.Node, client *agentclient.Client, extra map[string]any,
) bool {
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return true
	}
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		matched := routeClaim(module.Routes, c.Request.Method, path)
		if legacy && legacyClaim(module.LegacyRoutes, path) {
			matched = true
		}
		if !matched {
			continue
		}
		allowed, permErr := nodemodule.Permission(c.Request.Context(), node, client, module.Name, "http")
		if permErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": permErr.Error()})
			return true
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the http permission"})
			return true
		}
		body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
		params := map[string]any{
			"method": c.Request.Method, "path": path,
			"query": c.Request.URL.RawQuery, "body": string(body),
			"legacy": legacy,
			// An artifact handler cannot read the Gin context, so the
			// dispatcher forwards the service-token rule, the authenticated
			// caller, the verified two-factor state and the node principal as
			// data. A read-only token must keep its secret redaction after the
			// API moves into the module, the management handlers resolve the
			// caller for the history entries they write, a handler with its own
			// conditional step-up gate (the host public-key reader) must see the
			// same proof the core gate used, and the node artifact must see the
			// principal a pairing upgrade was authenticated with.
			"read_only_token":     internalmcp.IsReadOnlyServiceTokenRequest(c),
			"verified_two_factor": middleware.CallerVerifiedTwoFactor(c),
			"user":                currentUserID(c),
		}
		for key, value := range nodeAuthParams(c) {
			params[key] = value
		}
		for key, value := range runtimeNodeParams(c) {
			params[key] = value
		}
		for key, value := range extra {
			params[key] = value
		}
		raw, runErr := nodemodule.Run(c.Request.Context(), node, client, module.Name, "http", params)
		if runErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": runErr.Error()})
			return true
		}
		modulehttp.Write(c, raw)
		markModuleAuditSensitivity(c, raw)
		return true
	}
	return false
}

// DispatchNodesLegacy serves one migrated nodes management route from the
// controller-local artifact. Node management is controller-local: a runtime
// (minimal-agent) node cannot host a controller artifact, so the request is
// never dispatched to the agent. A selected full node is proxied by the Proxy
// middleware before this handler runs, exactly as the builtin mount behaved.
//
// The enabled-node WebSocket, node transport and the analytic status poller
// stay in the core. The live status belongs to this process, so a snapshot
// travels with the action. A node registry mutation also refreshes the core's
// cache and poller: the artifact's own invalidation only clears the artifact
// process cache, which the core never reads.
func DispatchNodesLegacy(c *gin.Context) {
	extra := map[string]any{"node_status": analytic.SnapshotNodeMap()}
	matched := dispatchToModuleWith(c, c.Request.URL.Path, true, nil, nil, extra)
	if matched && nodeRegistryMutation(c.Request.Method, c.Request.URL.Path) {
		cache.InvalidateNodeCache()
		analytic.ReloadNodesStatus()
	}
	if !matched {
		c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
		return
	}
	c.Abort()
}

// nodeRegistryMutation reports whether a nodes management request changes the
// enabled-node records the core's analytic poller and enabled-node feed read.
// It mirrors the handlers that called refreshNodeState before the migration.
func nodeRegistryMutation(method, path string) bool {
	switch method {
	case http.MethodPost, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	if path == "/api/nodes" || path == "/api/nodes/load_from_settings" {
		return true
	}
	const prefix = "/api/nodes/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(path, prefix), "/")
	// POST /api/nodes/:id edits a record, PATCH /api/nodes/:id recovers it and
	// DELETE /api/nodes/:id removes it. Deeper paths (and the named actions
	// reload_nginx, restart_nginx and sync) do not change the set of enabled
	// nodes, so only a numeric id segment counts.
	if len(segments) != 1 || segments[0] == "" {
		return false
	}
	_, err := strconv.ParseUint(segments[0], 10, 64)
	return err == nil
}

// DispatchLegacyStream serves a migrated streaming HTTP endpoint. The route is
// registered explicitly on the controller-local group: unlike the buffered
// DispatchLegacy it writes the module's typed start line as the response head
// and flushes every body chunk, so SSE responses keep their streaming and
// cancellation semantics. A selected remote node is not tunneled; the AI
// streaming surface is controller-local.
func DispatchLegacyStream(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if node != nil {
		c.JSON(http.StatusNotImplemented, gin.H{"message": "remote module streaming is not supported"})
		return
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	path := c.Request.URL.Path
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		if !legacyClaim(module.LegacyRoutes, path) {
			continue
		}
		allowed, permErr := nodemodule.Permission(c.Request.Context(), node, client, module.Name, "http")
		if permErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": permErr.Error()})
			return
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the http permission"})
			return
		}
		body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
		started := false
		buffered, runErr := plugins.RunActionStream(
			c.Request.Context(), module.Name, "http_stream", map[string]any{
				"method": c.Request.Method, "path": path,
				"query": c.Request.URL.RawQuery, "body": string(body),
				"legacy":          true,
				"read_only_token": internalmcp.IsReadOnlyServiceTokenRequest(c),
				"user":            currentUserID(c),
			},
			func(start agentapi.ModuleStreamStart) error {
				started = true
				for key, value := range start.Headers {
					c.Header(key, value)
				}
				if start.ContentType != "" {
					c.Header("Content-Type", start.ContentType)
				}
				status := start.Status
				if status == 0 {
					status = http.StatusOK
				}
				c.Writer.WriteHeader(status)
				c.Writer.Flush()
				return nil
			},
			func(chunk []byte) error {
				if _, err := c.Writer.Write(chunk); err != nil {
					return err
				}
				c.Writer.Flush()
				return nil
			},
		)
		if runErr != nil {
			if !started {
				c.JSON(http.StatusBadGateway, gin.H{"message": runErr.Error()})
				c.Abort()
				return
			}
			// The response head is already on the wire, so a failure can only
			// truncate the stream. Record it for the audit/error pipeline.
			_ = c.Error(runErr)
			c.Abort()
			return
		}
		if buffered != nil {
			modulehttp.Write(c, buffered)
			markModuleAuditSensitivity(c, buffered)
		}
		c.Abort()
		return
	}
	c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
}

// DispatchLegacyWS lets an enabled local duplex module take over a WebSocket
// prefix. Remote duplex modules are not tunneled here yet.
func DispatchLegacyWS(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if node != nil {
		c.JSON(http.StatusNotImplemented, gin.H{"message": "remote module WebSocket is not supported"})
		return
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	path := c.Request.URL.Path
	for _, module := range modules {
		if !module.Installed || !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		if legacyClaim(module.LegacyRoutes, path) {
			plugins.WebSocketForModule(c, module.Name)
			return
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
}
