package router

import (
	"context"
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/crypto"
	"github.com/0xJacky/Nginx-UI/api/event"
	modules "github.com/0xJacky/Nginx-UI/api/modules"
	"github.com/0xJacky/Nginx-UI/api/nginx"
	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/api/public"
	"github.com/0xJacky/Nginx-UI/api/system"
	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/kernel"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modules/acme"
	aimcp "github.com/0xJacky/Nginx-UI/internal/modules/ai/mcp"
	backupmodule "github.com/0xJacky/Nginx-UI/internal/modules/backup"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	dnsmodule "github.com/0xJacky/Nginx-UI/internal/modules/dns"
	"github.com/0xJacky/Nginx-UI/internal/modules/hostmode"
	logapi "github.com/0xJacky/Nginx-UI/internal/modules/logmanagement/logapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/analytic"
	nginxaccesslist "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/access_list"
	nginxconfig "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/config"
	nginxingress "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/ingress"
	nginxpagess "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/pages"
	nginxsites "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/sites"
	nginxsnippet "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/snippet"
	nginxstreams "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/streams"
	nginxtemplate "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/template"
	nginxupstream "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/upstream"
	nodesmodule "github.com/0xJacky/Nginx-UI/internal/modules/nodes"
	"github.com/0xJacky/Nginx-UI/internal/modules/notify/testmessage"
	selfcheckmodule "github.com/0xJacky/Nginx-UI/internal/modules/selfcheck"
	terminalmodule "github.com/0xJacky/Nginx-UI/internal/modules/terminal"
	upgrademodule "github.com/0xJacky/Nginx-UI/internal/modules/upgrade"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/debug"
	"github.com/uozi-tech/cosy/logger"
)

// analyticRouteHandler selects who serves one analytics route. A runtime
// (minimal-agent) node runs only the minimal agent, which cannot host the
// metrics-display controller artifact, so dispatching these paths to the
// node's module host answers 404 for the HTTP endpoint and 501 for the
// streams. Such a node keeps the pre-migration controller-served behavior
// instead. Every other request, including a local full core, dispatches to the
// artifact exactly as before. The artifact handler stays a parameter so a test
// can prove the runtime branch never reaches it.
func analyticRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// selfcheckRouteHandler selects who serves a self-check route. A runtime
// (minimal-agent) node runs only the minimal agent, which cannot host the
// selfcheck controller artifact, so the controller keeps the pre-migration
// handler and the agent's selfcheck-node task set. Every other request,
// including a local full core, dispatches to the artifact exactly as before.
// The artifact handler stays a parameter so a test can prove the runtime branch
// never reaches it.
func selfcheckRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// certStoreRouteHandler selects who serves a certificate HTTP route. A
// runtime (minimal-agent) node cannot host a controller artifact, so the
// controller keeps the pre-migration handler, which scopes the certificate
// view to the records synced to that node. Every other request, including a
// local full core, dispatches to the certificate artifact exactly as before.
// The artifact handler stays a parameter so a test can prove the runtime
// branch never reaches it.
func certStoreRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// acmeRouteHandler selects who serves an ACME management route. A runtime
// (minimal-agent) node cannot host a controller artifact, and the ACME account
// and DNS credential handlers dispatch registration and rotation to the node's
// acme-node module, so the controller keeps the pre-migration handler for that
// case. Every other request, including a local full core, dispatches to the
// acme controller artifact. Certificate issuance is not part of this wrapper:
// its WebSocket stays core-owned.
func acmeRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// terminalRouteHandler selects who serves /api/pty. The controller-local PTY
// moved into the terminal artifact, so every ordinary request is dispatched
// through the local WebSocket gateway. A runtime (minimal-agent) node cannot
// host a controller artifact, so its PTY is proxied to the agent's
// terminal-node module by the core handler instead.
//
// The demo refusal stays before the upgrade: the gateway upgrades first and an
// artifact can only close the connection, which the browser renders as an
// opaque failure. A demo node exposes no PTY at all; its frontend renders a
// simulated shell that never leaves the browser. The runtime branch keeps the
// pre-migration order, where the agent proxy was selected before that refusal.
func terminalRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		if middleware.BlockInDemo(c) {
			return
		}
		artifact(c)
	}
}

// nginxManagementRouteHandler selects who serves an nginx-management HTTP
// route. A runtime (minimal-agent) node cannot host a controller artifact, so
// the controller keeps the pre-migration handler, which scopes the view to the
// sites and streams deployed to that node. Every other request, including a
// local full core, dispatches to the nginx-management artifact exactly as
// before. The artifact handler stays a parameter so a test can prove the
// runtime branch never reaches it.
func nginxManagementRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// backupRouteHandler selects who serves a backup HTTP route. A runtime
// (minimal-agent) node cannot host a controller artifact, so the controller
// keeps the pre-migration handler: it creates the archive (or reads the
// auto-backup table) in this process. Every other request, including a local
// full core, dispatches to the backup artifact. The artifact handler stays a
// parameter so a test can prove the runtime branch never reaches it.
func backupRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// hostModeRouteHandler selects who serves a host setup route. A runtime
// (minimal-agent) node cannot host a controller artifact, so the controller
// keeps the pre-migration handler: the wizard reads the local settings and SSH
// material and opens SSH sessions from this process. Every other request,
// including a local full core, dispatches to the host-mode artifact. The
// artifact handler stays a parameter so a test can prove the runtime branch
// never reaches it.
//
// A runtime node does not actually reach the runtime branch today: the Proxy
// middleware rejects /api/host/setup before the route because the prefix is not
// in runtimeRoutePrefixes, which is the pre-migration behavior as well (a
// minimal agent has no nginx control target to configure over SSH). The core
// handler is kept as the fallback for the case the prefix becomes reachable.
func hostModeRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// dnsRouteHandler selects who serves a DNS domain, record or DDNS route. A
// runtime (minimal-agent) node cannot host a controller artifact, so the
// controller keeps the pre-migration handler, which reads and writes the domain
// table in this process. Every other request, including a local full core,
// dispatches to the dns controller artifact. The artifact handler stays a
// parameter so a test can prove the runtime branch never reaches it.
func dnsRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// nodesRouteHandler serves one nodes management route from the controller-local
// artifact. Node management is controller-local: a runtime (minimal-agent) node
// cannot host a controller artifact, so the request is never dispatched to the
// agent. A selected full node is proxied by Proxy before the handler runs,
// exactly as the builtin mount behaved. The proxy policy for the nodes routes
// already refuses a runtime node whose path the pre-migration Proxy refused
// (for example POST /api/namespace/sync), so that behavior is unchanged.
func nodesRouteHandler(c *gin.Context) {
	modules.DispatchNodesLegacy(c)
}

// registerNodesHTTPRoutes mounts the node and namespace management surface on
// the authenticated proxy group. The routes are registered explicitly so the
// group middleware runs before the artifact dispatch, and every route keeps the
// gates the builtin mount applied: pairing and the reads stay on the group
// authentication, the administrator surface keeps the interactive-user and
// secure-session gates, and the remaining mutations keep the secure-session
// step-up gate.
//
// The enabled-node WebSocket is not registered here or claimed by the
// artifact: it stays core-owned on the WebSocket group below. The host reboot
// control is registered with its original gates but kept separate from the
// generic proxy route audit, exactly like the builtin mount did.
func registerNodesHTTPRoutes(r *gin.RouterGroup) {
	wrap := nodesRouteHandler

	// The node secret is the only thing a relationship starts from, so an
	// upgrade arrives already authenticated by the group middleware like any
	// other node request. The node reads the builtin mount left ungated stay
	// that way.
	r.POST("/node/pair/upgrade", wrap)
	r.GET("/nodes", wrap)
	r.GET("/node_inventory_summary", wrap)
	r.GET("/nodes/:id", wrap)

	admin := r.Group("", middleware.RequireInteractiveUser(), middleware.RequireSecureSession())
	{
		admin.POST("/nodes", wrap)
		admin.POST("/nodes/:id", wrap)
		admin.PATCH("/nodes/:id", wrap)
		admin.DELETE("/nodes/:id", wrap)
		admin.POST("/nodes/load_from_settings", wrap)
		admin.GET("/nodes/:id/secret", wrap)
		admin.GET("/nodes/:id/credentials", wrap)
		admin.POST("/nodes/:id/credentials/rotate", wrap)
		admin.POST("/nodes/:id/auth-upgrade/retry", wrap)
		admin.GET("/node/credentials", wrap)
		admin.DELETE("/node/credentials/:credential_id", wrap)
	}

	// The controller credential rotation is authenticated by the node
	// principal the handler validates, not by an interactive session.
	r.POST("/node/credentials/:credential_id/rotation", wrap)
	r.POST("/node/credentials/:credential_id/rotation/confirm", wrap)

	mutations := r.Group("", middleware.RequireSecureSession())
	{
		mutations.POST("/nodes/reload_nginx", wrap)
		mutations.POST("/nodes/restart_nginx", wrap)
		mutations.POST("/nodes/sync", wrap)
		mutations.POST("/namespace/sync", wrap)
		mutations.POST("/namespaces/:id/sync", wrap)
		mutations.POST("/namespaces", wrap)
		mutations.POST("/namespaces/:id", wrap)
		mutations.DELETE("/namespaces/:id", wrap)
		mutations.POST("/namespaces/:id/recover", wrap)
		mutations.POST("/namespaces/order", wrap)
	}

	r.GET("/namespaces", wrap)
	r.GET("/namespaces/:id", wrap)

	reboot := r.Group("", middleware.RequireInteractiveUser(), middleware.RequireSecureSession())
	reboot.POST("/nodes/:id/reboot", wrap)
}

// registerDNSHTTPRoutes mounts the DNS domain, record and DDNS HTTP surface on
// the authenticated proxy group. The routes are registered explicitly so the
// group middleware runs before the artifact dispatch, and every mutation keeps
// the secure-session step-up and the demo refusal the builtin mount applied to
// it; reads stay authenticated by the group. A runtime node is served by the
// core handler because a minimal agent cannot host a controller artifact.
//
// The DNS-01 challenge actions (/api/dns/challenge/*) stay core-owned: they
// dispatch to the selected node's runtime dns-node executor, so they must keep
// working when the artifact is disabled or removed. They are registered here
// with their original secure-session gate and are never dispatched to the
// artifact.
func registerDNSHTTPRoutes(r *gin.RouterGroup) {
	wrap := func(handler gin.HandlerFunc) gin.HandlerFunc {
		return dnsRouteHandler(handler, modules.DispatchLegacy)
	}

	r.GET("/dns/domains", wrap(dnsmodule.ListDomains))
	r.GET("/dns/domains/:id", wrap(dnsmodule.GetDomain))
	r.GET("/dns/domains/:id/records", wrap(dnsmodule.ListRecords))
	r.GET("/dns/domains/:id/record-lines", wrap(dnsmodule.ListRecordLines))
	r.GET("/dns/domains/:id/ddns", wrap(dnsmodule.GetDDNSConfig))
	r.GET("/dns/ddns", wrap(dnsmodule.ListDDNSConfig))

	// Every mutation here is relayed to a real DNS provider API with stored
	// credentials, so none of it belongs on a public demo.
	r.POST("/dns/domains",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.CreateDomain))
	r.POST("/dns/domains/:id",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.UpdateDomain))
	r.DELETE("/dns/domains/:id",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.DeleteDomain))
	r.POST("/dns/domains/:id/records",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.CreateRecord))
	r.PUT("/dns/domains/:id/records/:record_id",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.UpdateRecord))
	r.DELETE("/dns/domains/:id/records/:record_id",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.DeleteRecord))
	r.PUT("/dns/domains/:id/ddns",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.UpdateDDNSConfig))
	r.DELETE("/dns/domains/:id/ddns",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), wrap(dnsmodule.DeleteDDNSConfig))

	challenge := r.Group("/dns/challenge", middleware.RequireSecureSession())
	{
		challenge.POST("/present", dnsmodule.PresentDNSChallenge)
		challenge.POST("/cleanup", dnsmodule.CleanupDNSChallenge)
		challenge.POST("/check", dnsmodule.CheckDNSChallenge)
	}
}

// registerNginxManagementHTTPRoutes mounts the management HTTP surface on the
// authenticated proxy group. The routes come from the handler packages' shared
// table, so each mutation keeps the builtin secure-session gate and the routes
// the demo refused keep their refusal; a CoreOwned route (site navigation
// reads, upstream availability snapshots, ingress mutations) keeps its core
// handler instead of dispatching to the artifact.
func registerNginxManagementHTTPRoutes(r *gin.RouterGroup) {
	wrap := func(handler gin.HandlerFunc) gin.HandlerFunc {
		return nginxManagementRouteHandler(handler, modules.DispatchLegacy)
	}
	nginxsites.RegisterCoreHTTP(r, wrap)
	nginxstreams.RegisterCoreHTTP(r, wrap)
	nginxsnippet.RegisterCoreHTTP(r, wrap)
	nginxaccesslist.RegisterCoreHTTP(r, wrap)
	nginxconfig.RegisterCoreHTTP(r, wrap)
	nginxtemplate.RegisterCoreHTTP(r, wrap)
	nginxupstream.RegisterCoreHTTP(r, wrap)
	nginxingress.RegisterCoreHTTP(r, wrap)
}

// logStoreRouteHandler selects who serves one nginx log HTTP route. A runtime
// (minimal-agent) node cannot host a controller artifact, so the controller
// keeps the pre-migration handler, which reads the raw log through the node's
// log-display module. Every other request, including a local full core,
// dispatches to the log-store daemon artifact, which owns the indexer, the
// searcher and the analytics service. The artifact handler stays a parameter so
// a test can prove the runtime branch never reaches it.
func logStoreRouteHandler(runtimeFallback, artifact gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if nodecontext.IsRuntime(c) {
			runtimeFallback(c)
			return
		}
		artifact(c)
	}
}

// registerLogStoreHTTPRoutes mounts the log-management HTTP surface on the
// authenticated proxy group. The log-management builtin keeps the page, the
// feature flag, the public geo boundary route and the log streaming WebSocket,
// so the HTTP routes are registered explicitly here: the group middleware runs
// before the artifact dispatch, and the mutations keep the runtime-page refusal
// and the secure-session step-up gate they had as builtin routes. The requests
// are served by the log-store daemon on a full node and by the core handler on a
// runtime node.
func registerLogStoreHTTPRoutes(r *gin.RouterGroup) {
	wrap := func(runtimeFallback gin.HandlerFunc) gin.HandlerFunc {
		return logStoreRouteHandler(runtimeFallback, modules.DispatchLegacy)
	}
	r.GET("/nginx_logs", wrap(logapi.GetLogList))
	// Legacy aliases kept for clients that still post to the bare path.
	r.POST("/nginx_log", wrap(logapi.GetNginxLogPage))
	r.POST("/nginx_log/page", wrap(logapi.GetNginxLogPage))
	r.POST("/nginx_log/analytics", logapi.RuntimeLogPageOnly, wrap(logapi.GetLogAnalytics))
	r.GET("/nginx_log/entries", wrap(logapi.GetLogEntries))
	r.POST("/nginx_log/search", wrap(logapi.AdvancedSearchLogs))
	r.GET("/nginx_log/preflight", wrap(logapi.GetLogPreflight))
	r.POST("/nginx_log/dashboard", wrap(logapi.GetDashboardAnalytics))
	r.POST("/nginx_log/geo/world", wrap(logapi.GetWorldMapData))
	r.POST("/nginx_log/geo/china", wrap(logapi.GetChinaMapData))
	r.POST("/nginx_log/geo/china/city", wrap(logapi.GetChinaCityMapData))
	r.POST("/nginx_log/geo/stats", wrap(logapi.GetGeoStats))
	r.POST("/nginx_log/index/rebuild",
		logapi.RuntimeLogPageOnly, middleware.RequireSecureSession(), wrap(logapi.RebuildIndex))
	r.POST("/nginx_log/settings/advanced_indexing/enable",
		logapi.RuntimeLogPageOnly, middleware.RequireSecureSession(), wrap(logapi.EnableAdvancedIndexing))
	r.POST("/nginx_log/settings/advanced_indexing/disable",
		logapi.RuntimeLogPageOnly, middleware.RequireSecureSession(), wrap(logapi.DisableAdvancedIndexing))
	r.GET("/nginx_log/settings/advanced_indexing/status", wrap(logapi.GetAdvancedIndexingStatus))
	r.GET("/nginx_log/default_log_dir", wrap(logapi.GetDefaultLogDir))
}

// notifyMutation keeps the caller gates every migrated notify mutation
// requires. Reads stay authenticated by the group.
func notifyMutation(handlers ...gin.HandlerFunc) []gin.HandlerFunc {
	guards := []gin.HandlerFunc{
		middleware.RequireInteractiveUser(),
		middleware.RequireSecureSession(),
		middleware.RejectInDemo(),
	}
	return append(guards, handlers...)
}

func InitRouter() {
	// The advanced-indexing handler starts the log service. In the core that
	// service must live under kernel.Context, not the request context, or it
	// would stop when the enable request ended. The log-store daemon installs
	// its own process context through the same seam.
	logapi.SetServiceContextProvider(func(*gin.Context) context.Context { return kernel.Context })

	r := cosy.GetEngine()

	r.GET("/healthz", public.Healthz)

	// Must run before anything that reads the client IP, including audit.
	r.Use(middleware.UnixPeerAddr())
	r.Use(audit.LoggingMiddleware())

	if err := configureTrustedProxies(r); err != nil {
		logger.Fatalf("Configure trusted proxies: %v", err)
	}

	// Add CORS middleware to allow all origins
	r.Use(middleware.CORS())

	initEmbedRoute(r)

	// The public maintenance pages stay core-owned: they are unauthenticated
	// and must render even when the nginx-management artifact is disabled or
	// removed, so they are registered on the engine root instead of the API
	// group.
	nginxpagess.InitRouter(r)

	r.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{
			"message": "not found",
		})
	})

	root := r.Group("/api", middleware.IPWhiteList())
	{
		public.InitRouter(root)
		crypto.InitPublicRouter(root)

		system.InitPublicRouter(root)

		// The external identity callbacks moved into the users-ext controller
		// artifact. They stay on the public group because an identity provider
		// redirects the browser back before a session exists, so no
		// RequireSecureSession gate applies. The routes are registered
		// explicitly so a missing or disabled artifact answers 404 instead of
		// falling back to a compiled-in handler: the operator loses OIDC and
		// CASdoor sign-in until the artifact is installed again. They are
		// controller-local; a browser login callback belongs to this core even
		// when the UI manages a runtime node, because the runtime agent cannot
		// host a controller artifact and the state cookie lives here.
		root.GET("/casdoor_uri", modules.DispatchPublicLegacy)
		root.POST("/casdoor_callback", modules.DispatchPublicLegacy)
		root.GET("/oidc_uri", modules.DispatchPublicLegacy)
		root.GET("/oidc_callback", modules.DispatchPublicLegacy)
		root.POST("/oidc_callback", modules.DispatchPublicLegacy)

		setup := root.Group("/setup", middleware.SetupAuthRequired())
		{
			system.InitSetupRouter(setup)
			// The self-check setup routes stay core-owned: they must work
			// before the instance is configured and before the module host
			// can resolve the controller artifact. They keep the proxy
			// middleware the builtin registration applied.
			selfCheckSetup := setup.Group("self_check", middleware.Proxy())
			selfCheckSetup.GET("", selfcheckmodule.SelfCheck)
			selfCheckSetup.POST("/:name/fix", selfcheckmodule.SelfCheckFix)
			selfCheckSetup.GET("timeout", selfcheckmodule.TimeoutCheck)
			setup.GET("self_check/websocket", middleware.ProxyWs(), selfcheckmodule.CheckWebSocket)
			// Setup-time restore stays core-owned: it replaces the application
			// database and files before the first login and must work before
			// the module host can dispatch a controller artifact. The install
			// secret authentication and the encrypted form gate are unchanged.
			setup.POST("restore", middleware.EncryptedForm(), backupmodule.RestoreBackup)
		}

		// Local-only routes (no proxy) - authorization required. Account and
		// secure-session state belong to the controller that authenticated the
		// browser, even while the UI is managing a selected remote node.
		local := root.Group("/", middleware.AuthRequired())
		{
			// The AI LLM surface is a controller-local capability artifact.
			// POST /llm streams, so it is dispatched through the streaming
			// transport; the configuration and listing routes stay buffered.
			local.POST("/llm", modules.DispatchLegacyStream)
			local.POST("/llm/models", modules.DispatchLegacy)
			local.GET("/llm/chat_models", modules.DispatchLegacy)
			// Saving the assistant model list changes controller settings, so
			// it keeps the step-up guards the builtin route had.
			local.PUT("/llm/chat_models",
				middleware.RequireSecureSession(), middleware.RejectInDemo(), modules.DispatchLegacy)
			local.POST("/generate_title", modules.DispatchLegacy)
			local.GET("/code_completion/enabled", modules.DispatchLegacy)
			// Restoring an uploaded backup replaces the application database
			// and files, rewrites app.ini and restarts this process through
			// risefront, so it stays core-owned even when the backup artifact
			// is installed. It is controller-local: the selected remote node is
			// ignored, exactly like the account routes above. The route keeps
			// the builtin interactive-user, secure-session, demo and encrypted
			// form gates in their original order.
			local.POST("/restore",
				middleware.RequireInteractiveUser(),
				middleware.RequireSecureSession(),
				middleware.RejectInDemo(),
				middleware.EncryptedForm(),
				backupmodule.RestoreBackup)
		}

		// Local-only WebSocket routes (no proxy). WebSocket handshakes cannot
		// carry an Authorization header, so they must use AuthRequiredWS, which
		// also accepts the token from the query string.
		localWs := root.Group("/", middleware.AuthRequiredWS())
		{
			// The code completion WebSocket is controller-local; a browser
			// authenticates the handshake with the token query parameter.
			localWs.GET("/code_completion", modules.DispatchLegacyWS)
			// The terminal PTY moved into the terminal artifact. The route
			// keeps the builtin gates on the controller, then the wrapper picks
			// the runtime-agent proxy or the artifact gateway.
			terminalmodule.InitRouter(localWs, terminalRouteHandler(terminalmodule.Pty, modules.DispatchLegacyWS))
		}

		// Authorization required and not websocket request
		g := root.Group("/", middleware.AuthRequired(), middleware.Proxy())
		// A module that claims an existing prefix takes the request before the
		// built-in handler, which lets a capability move into a module without
		// changing the frontend in the same step.
		g.Use(modules.LegacyDispatch())
		{
			debug.InitRouter(g)
			nginx.InitRouter(g)
			nginx.InitPerformanceModuleRouter(g)
			system.InitPrivateRouter(g)
			modules.InitRouter(g)
			plugins.InitRouter(g)
			// The MCP transport and service-token management belong to the AI
			// capability but stay in the core: they authenticate with service
			// tokens and node credentials, so they are not part of the
			// artifact. They used to be mounted by the ai builtin.
			aimcp.InitManagementRouter(g)
			// Migrated prefixes need an explicit route so the group middleware
			// (including LegacyDispatch) runs before Gin returns 404.
			g.Any("/licenses", modules.DispatchLegacy)
			g.Any("/licenses/*path", modules.DispatchLegacy)
			g.Any("/geolite/status", modules.DispatchLegacy)
			// The node card stays core-owned: a full-node peer exchanges it with
			// GET /api/node and a runtime agent is answered from its versioned
			// API. It is not part of the dashboard prefix the artifact claims.
			g.GET("/node", analytic.GetNode)
		}

		// Migrated controller APIs get their own authenticated proxy group
		// without the group-level LegacyDispatch above: that middleware
		// forwards a claimed prefix before any route middleware runs, which
		// would skip the interactive-user and secure-session gates on the
		// mutations. Registering explicit method and path routes keeps the
		// gates ordered before the module dispatch. Notification deletes keep
		// the builtin policy (any authenticated caller, no step-up gate).
		migrated := root.Group("/", middleware.AuthRequired(), middleware.Proxy())
		{
			// The dashboard analytics API moved into the metrics-display
			// artifact. The read-only prefix has no extra gates; the artifact
			// forwards the core-owned analytics payloads. A runtime node does
			// not host the artifact, so it is served by the controller.
			migrated.GET("/analytic/init", analyticRouteHandler(analytic.GetAnalyticInit, modules.DispatchLegacy))

			// The self-check API moved into the selfcheck controller artifact.
			// A runtime node does not host the artifact, so it is served by the
			// core handler (which dispatches the agent's selfcheck-node task
			// set) instead. The fix route keeps the secure-session step-up gate
			// ahead of the dispatch.
			migrated.GET("/self_check", selfcheckRouteHandler(selfcheckmodule.SelfCheck, modules.DispatchLegacy))
			migrated.GET("/self_check/timeout", selfcheckRouteHandler(selfcheckmodule.TimeoutCheck, modules.DispatchLegacy))
			migrated.POST("/self_check/:name/fix",
				middleware.RequireSecureSession(),
				selfcheckRouteHandler(selfcheckmodule.SelfCheckFix, modules.DispatchLegacy))

			// The backup archive download and the auto-backup configuration
			// API moved into the backup controller artifact. The routes are
			// registered explicitly so the group middleware runs before the
			// artifact dispatch, and every mutation keeps the secure-session
			// step-up gate; running a job, testing S3 and un-deleting a
			// configuration keep the demo refusal they had as builtin routes.
			// A runtime node is served by the core handler because a minimal
			// agent cannot host a controller artifact. Restore stays
			// core-owned on the controller-local group above, and the setup
			// restore route stays on the setup group.
			migrated.GET("/backup",
				middleware.RequireSecureSession(), middleware.RejectInDemo(),
				backupRouteHandler(backupmodule.CreateBackup, modules.DispatchLegacy))
			migrated.GET("/auto_backup",
				backupRouteHandler(backupmodule.GetAutoBackupList, modules.DispatchLegacy))
			migrated.GET("/auto_backup/:id",
				backupRouteHandler(backupmodule.GetAutoBackup, modules.DispatchLegacy))
			migrated.POST("/auto_backup",
				middleware.RequireSecureSession(),
				backupRouteHandler(backupmodule.CreateAutoBackup, modules.DispatchLegacy))
			migrated.POST("/auto_backup/:id",
				middleware.RequireSecureSession(),
				backupRouteHandler(backupmodule.ModifyAutoBackup, modules.DispatchLegacy))
			migrated.DELETE("/auto_backup/:id",
				middleware.RequireSecureSession(),
				backupRouteHandler(backupmodule.DestroyAutoBackup, modules.DispatchLegacy))
			// PATCH only un-deletes a soft-deleted auto-backup configuration;
			// it does not replace application data or restart the process.
			migrated.PATCH("/auto_backup/:id",
				middleware.RequireSecureSession(), middleware.RejectInDemo(),
				backupRouteHandler(backupmodule.RestoreAutoBackup, modules.DispatchLegacy))
			migrated.POST("/auto_backup/:id/run",
				middleware.RequireSecureSession(), middleware.RejectInDemo(),
				backupRouteHandler(backupmodule.RunAutoBackup, modules.DispatchLegacy))
			migrated.POST("/auto_backup/test_s3",
				middleware.RequireSecureSession(), middleware.RejectInDemo(),
				backupRouteHandler(backupmodule.TestS3Connection, modules.DispatchLegacy))

			// The host setup wizard moved into the host-mode controller
			// artifact. The routes are registered explicitly so the group
			// middleware runs before the artifact dispatch, and they keep the
			// exact gates the builtin mount applied: the whole surface refuses
			// in demo mode and needs a secure session, and every mutation and
			// every outbound SSH probe additionally needs a verified two-factor
			// session (or a node principal's proxy proof). The read-only
			// preview and the public-key reader keep the weaker secure-session
			// gate; the reader applies its own stronger gate for an unmanaged
			// key path inside the handler. Nothing here must work before the
			// instance is configured or before the artifact is installed: the
			// wizard prepares the SSH settings the operator saves afterwards,
			// and the CLI (internal/cmd host-setup) remains the pre-host setup
			// path. The SSH transport, the setup service, the nginx host runner
			// state and the settings ownership stay core-owned.
			hostSetup := migrated.Group("/host/setup",
				middleware.RejectInDemo(), middleware.RequireSecureSession())
			{
				hostSetup.GET("/preview",
					hostModeRouteHandler(hostmode.Preview, modules.DispatchLegacy))
				hostSetup.POST("/preview",
					hostModeRouteHandler(hostmode.Preview, modules.DispatchLegacy))
				hostSetup.GET("/publickey",
					hostModeRouteHandler(hostmode.GetPublicKey, modules.DispatchLegacy))
			}
			hostSetupVerified := hostSetup.Group("",
				middleware.RequireVerifiedTwoFactorOrProxy(hostmode.HostSetupTwoFactorMessage))
			{
				hostSetupVerified.POST("/keypair",
					hostModeRouteHandler(hostmode.GenerateKeypair, modules.DispatchLegacy))
				hostSetupVerified.DELETE("/keypair",
					hostModeRouteHandler(hostmode.DeleteKeypair, modules.DispatchLegacy))
				hostSetupVerified.GET("/ssh-targets",
					hostModeRouteHandler(hostmode.SSHTargets, modules.DispatchLegacy))
				hostSetupVerified.POST("/connection",
					hostModeRouteHandler(hostmode.TestConnection, modules.DispatchLegacy))
				hostSetupVerified.POST("/discover",
					hostModeRouteHandler(hostmode.Discover, modules.DispatchLegacy))
				hostSetupVerified.POST("/diagnose",
					hostModeRouteHandler(hostmode.Diagnose, modules.DispatchLegacy))
				hostSetupVerified.POST("/verify",
					hostModeRouteHandler(hostmode.Verify, modules.DispatchLegacy))
				hostSetupVerified.POST("/host-key/scan",
					hostModeRouteHandler(hostmode.ScanHostKey, modules.DispatchLegacy))
				hostSetupVerified.POST("/host-key/trust",
					hostModeRouteHandler(hostmode.TrustScannedHostKey, modules.DispatchLegacy))
				hostSetupVerified.POST("/host-key/replace",
					hostModeRouteHandler(hostmode.ReplaceHostKey, modules.DispatchLegacy))
				hostSetupVerified.DELETE("/host-key",
					hostModeRouteHandler(hostmode.DeleteHostKey, modules.DispatchLegacy))
			}

			migrated.GET("/notifications", modules.DispatchLegacy)
			migrated.GET("/notifications/:id", modules.DispatchLegacy)
			migrated.DELETE("/notifications/:id", modules.DispatchLegacy)
			migrated.DELETE("/notifications", modules.DispatchLegacy)

			migrated.GET("/external_notifies", modules.DispatchLegacy)
			migrated.GET("/external_notifies/:id", modules.DispatchLegacy)
			migrated.POST("/external_notifies", notifyMutation(modules.DispatchLegacy)...)
			migrated.POST("/external_notifies/:id", notifyMutation(modules.DispatchLegacy)...)
			migrated.PUT("/external_notifies/:id", notifyMutation(modules.DispatchLegacy)...)
			migrated.PATCH("/external_notifies/:id", notifyMutation(modules.DispatchLegacy)...)
			migrated.DELETE("/external_notifies/:id", notifyMutation(modules.DispatchLegacy)...)

			// The audit read API is a controller artifact. Recording, the
			// audit file, rotation and retention stay in the core, and all
			// three routes are authenticated reads, so the group already
			// carries every guard they need.
			migrated.GET("/audit/events", modules.DispatchLegacy)
			migrated.GET("/audit/events/export", modules.DispatchLegacy)
			migrated.GET("/audit/module-actions", modules.DispatchLegacy)

			// The certificate store moved into the cert-store controller
			// artifact. The artifact claims the certificate HTTP prefixes; the
			// routes are registered explicitly so the group middleware runs
			// before the artifact dispatch, and the mutations keep the
			// secure-session step-up gate they had as builtin routes. A runtime
			// node is served by the core handler because a minimal agent cannot
			// host a controller artifact. The revocation WebSocket stays
			// core-owned on the WebSocket group below.
			migrated.GET("/certs", certStoreRouteHandler(certstore.GetCertList, modules.DispatchLegacy))
			migrated.GET("/certs/:id", certStoreRouteHandler(certstore.GetCert, modules.DispatchLegacy))
			migrated.POST("/certs/:id/download", certStoreRouteHandler(certstore.DownloadCert, modules.DispatchLegacy))
			migrated.POST("/cert_recommendation", certStoreRouteHandler(certstore.RecommendCert, modules.DispatchLegacy))
			migrated.POST("/certs",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.AddCert, modules.DispatchLegacy))
			migrated.POST("/certs/:id",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.ModifyCert, modules.DispatchLegacy))
			migrated.DELETE("/certs/:id",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.RemoveCert, modules.DispatchLegacy))
			migrated.POST("/cert_import",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.ImportExistingCert, modules.DispatchLegacy))
			migrated.POST("/cert_discover_new",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.DiscoverNewCerts, modules.DispatchLegacy))
			migrated.POST("/cert_parse_archive",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.ParseCertificateArchive, modules.DispatchLegacy))
			migrated.PUT("/cert_sync",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.SyncCertificate, modules.DispatchLegacy))
			migrated.POST("/self_signed_cert",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.GenerateSelfSignedCert, modules.DispatchLegacy))
			migrated.POST("/self_signed_cert/:id",
				middleware.RequireSecureSession(),
				certStoreRouteHandler(certstore.ModifySelfSignedCert, modules.DispatchLegacy))

			// The ACME management API moved into the acme controller artifact:
			// account CRUD, registration and key rotation, DNS credentials and
			// the DNS provider catalog. The routes are registered explicitly so
			// the group middleware runs before the artifact dispatch, and every
			// mutation keeps the secure-session step-up gate (registration and
			// rotation also keep the demo refusal) it had as a builtin. A
			// runtime node is served by the core handler because a minimal agent
			// cannot host a controller artifact and the handlers dispatch to the
			// node's acme-node module. Certificate issuance stays core-owned on
			// the WebSocket group below.
			migrated.GET("/certificate/dns_providers",
				acmeRouteHandler(acme.GetDNSProvidersList, modules.DispatchLegacy))
			migrated.GET("/certificate/dns_provider/:code",
				acmeRouteHandler(acme.GetDNSProvider, modules.DispatchLegacy))
			migrated.GET("/dns_credentials",
				acmeRouteHandler(acme.GetDnsCredentialList, modules.DispatchLegacy))
			migrated.GET("/dns_credentials/:id",
				acmeRouteHandler(acme.GetDnsCredential, modules.DispatchLegacy))
			migrated.POST("/dns_credentials",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.AddDnsCredential, modules.DispatchLegacy))
			migrated.POST("/dns_credentials/:id",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.EditDnsCredential, modules.DispatchLegacy))
			migrated.DELETE("/dns_credentials/:id",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.DeleteDnsCredential, modules.DispatchLegacy))

			migrated.GET("/acme_users",
				acmeRouteHandler(acme.GetAcmeUserList, modules.DispatchLegacy))
			migrated.GET("/acme_users/:id",
				acmeRouteHandler(acme.GetAcmeUser, modules.DispatchLegacy))
			migrated.POST("/acme_users",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.CreateAcmeUser, modules.DispatchLegacy))
			migrated.POST("/acme_users/:id",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.ModifyAcmeUser, modules.DispatchLegacy))
			// Registration creates an account on the upstream CA and rotation
			// changes its key there, so both keep the demo refusal.
			migrated.POST("/acme_users/:id/register",
				middleware.RequireSecureSession(), middleware.RejectInDemo(),
				acmeRouteHandler(acme.RegisterAcmeUser, modules.DispatchLegacy))
			migrated.POST("/acme_users/:id/rotate",
				middleware.RequireSecureSession(), middleware.RejectInDemo(),
				acmeRouteHandler(acme.RotateAcmeUser, modules.DispatchLegacy))
			migrated.DELETE("/acme_users/:id",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.DestroyAcmeUser, modules.DispatchLegacy))
			migrated.PATCH("/acme_users/:id",
				middleware.RequireSecureSession(),
				acmeRouteHandler(acme.RecoverAcmeUser, modules.DispatchLegacy))

			// The DNS domain, record and DDNS management API moved into the
			// dns controller artifact. The routes are registered explicitly so
			// the group middleware runs before the artifact dispatch, the
			// mutations keep the secure-session and demo gates they had as
			// builtin routes, and reads stay authenticated by the group. A
			// runtime node is served by the core handler because a minimal
			// agent cannot host a controller artifact. The DNS-01 challenge
			// actions stay core-owned in the same registration.
			registerDNSHTTPRoutes(migrated)

			// The node and namespace management API moved into the nodes
			// controller artifact. The routes are registered explicitly so the
			// group middleware runs before the artifact dispatch, and every
			// route keeps the gates the builtin mount applied: pairing and the
			// reads stay on the group authentication, the administrator
			// surface keeps the interactive-user and secure-session gates, and
			// the remaining mutations keep the secure-session step-up gate. A
			// runtime node is answered locally by the controller; the enabled
			// node WebSocket, node transport and credential state stay
			// core-owned.
			registerNodesHTTPRoutes(migrated)

			// The nginx management HTTP API moved into the nginx-management
			// controller artifact: sites, streams, snippets, access lists,
			// configuration, templates, the managed upstream API and the
			// ingress reads. The routes are registered from the handler
			// packages' shared table, so the group middleware runs before the
			// artifact dispatch and every mutation keeps its pre-migration
			// secure-session and demo gates. A runtime node is served by the
			// core handler because a minimal agent cannot host a controller
			// artifact. The stateful site-navigation and upstream availability
			// reads, the ingress mutations and the WebSocket routes stay
			// core-owned.
			registerNginxManagementHTTPRoutes(migrated)

			// The nginx log HTTP API moved into the log-store daemon
			// artifact together with the indexer, the searcher and the
			// analytics service. The page, its feature flag, the public geo
			// boundary route and the log streaming WebSocket stay core-owned.
			// The routes are registered explicitly so the group middleware runs
			// before the artifact dispatch and every mutation keeps its
			// pre-migration gates. A runtime node is served by the core handler
			// because a minimal agent cannot host a controller artifact.
			registerLogStoreHTTPRoutes(migrated)

			// The upgrade discovery API moved into the upgrade artifact. The
			// upgrade execution itself stays core-owned on the WebSocket group
			// below, because it restarts this process. /api/upgrade is not a
			// runtime route prefix, so the Proxy middleware keeps answering
			// 409 for a runtime node before the artifact is reached.
			migrated.GET("/upgrade/release", modules.DispatchLegacy)
			migrated.GET("/upgrade/current", modules.DispatchLegacy)
			migrated.GET("/upgrade/channel", modules.DispatchLegacy)
			migrated.POST("/upgrade/channel", modules.DispatchLegacy)

			// The AI session API moved into the same artifact. The provider
			// keeps the table; every route is an authenticated read or write
			// with the caller gates the builtin session handlers had (none).
			migrated.GET("/llm_sessions", modules.DispatchLegacy)
			migrated.GET("/llm_sessions/:session_id", modules.DispatchLegacy)
			migrated.POST("/llm_sessions", modules.DispatchLegacy)
			migrated.PUT("/llm_sessions/:session_id", modules.DispatchLegacy)
			migrated.DELETE("/llm_sessions/:session_id", modules.DispatchLegacy)
			migrated.POST("/llm_sessions/:session_id/duplicate", modules.DispatchLegacy)
			// Compatibility endpoints for the legacy file-based sessions.
			migrated.GET("/llm_messages", modules.DispatchLegacy)
			migrated.POST("/llm_messages", modules.DispatchLegacy)

			// The test message is notification delivery, which stays in the
			// core. Registering it on this group keeps it away from the
			// module dispatcher even though the external_notifies prefix is
			// claimed by the artifact.
			testmessage.InitRouter(migrated)
		}

		// Authorization required and websocket request (no cookie fallback to prevent CSWSH)
		w := root.Group("/", middleware.AuthRequiredWS(), middleware.ProxyWs())
		{
			event.InitRouter(w)
			nginx.InitWebSocketRouter(w)
			// The enabled-node WebSocket stays core-owned: it pushes the
			// in-process analytic node map and must keep working when the nodes
			// artifact is disabled or removed. It is registered here with its
			// original group middleware and is not claimed by the artifact.
			nodesmodule.InitWebSocketRouter(w)
			w.GET("/geolite/download", modules.DispatchLegacyWS)
			// The dashboard analytics streams moved into the metrics-display
			// artifact. One process per upgrade serves all three endpoints; the
			// original path travels in NGINX_UI_PLUGIN_PATH. A runtime node
			// does not host the artifact, so its streams are served by the
			// controller from the agent.
			w.GET("/analytic", analyticRouteHandler(analytic.Analytic, modules.DispatchLegacyWS))
			w.GET("/analytic/intro", analyticRouteHandler(analytic.GetNodeStat, modules.DispatchLegacyWS))
			w.GET("/analytic/nodes", analyticRouteHandler(analytic.GetNodesAnalytic, modules.DispatchLegacyWS))
			// The self-check probe moved into the selfcheck artifact. A
			// runtime node keeps the core handler because the minimal agent
			// cannot host a controller artifact.
			w.GET("/self_check/websocket", selfcheckRouteHandler(selfcheckmodule.CheckWebSocket, modules.DispatchLegacyWS))
			// Certificate revocation stays in the core process: it talks to a
			// real ACME CA and must run behind the secure-session step-up and
			// the demo refusal. The artifact claims the HTTP certificate
			// prefixes only, so the upgrade, the CA call and the record delete
			// remain core-owned. A runtime node keeps the pre-migration
			// controller-served feed.
			w.GET("/certs/:id/revoke",
				middleware.RequireSecureSession(), middleware.RejectInDemo(), certstore.RevokeCert)
			// Certificate issuance stays in the core process: it talks to a
			// real ACME CA and a minimal agent cannot host a controller
			// artifact. The acme artifact claims the management HTTP prefixes
			// only, so issuance keeps the secure-session and demo guards it had
			// as a builtin, and a runtime node keeps the agent-issued path.
			w.GET("/domain/:name/cert",
				middleware.RequireSecureSession(), middleware.RejectInDemo(), acme.IssueCert)
			// The upgrade execution stays in the core process: it runs
			// internal/upgrader and restarts this process through risefront.
			// The artifact claims the HTTP /api/upgrade prefix only, so this
			// path keeps the secure-session and demo guards it had as a
			// builtin.
			w.GET("/upgrade/perform", middleware.RequireSecureSession(), middleware.RejectInDemo(), upgrademodule.PerformCoreUpgrade)
			// The site navigation, HTTPS onboarding and upstream availability
			// WebSockets stay core-owned: they expose in-memory state a module
			// process cannot own. The site router adds the secure-session and
			// demo gates to the HTTPS onboarding route, exactly as the builtin
			// mount did.
			nginxsites.InitWebSocketRouter(w)
			nginxupstream.InitWebSocketRouter(w)
		}

		// Modules compiled into the core keep their public paths: their routes
		// are mounted on the same groups the built-in handlers used before the
		// capability moved into the module.
		plugins.MountBuiltinModules(plugins.MountPoints{Public: root, Local: local, Proxy: g, WebSocket: w, Setup: setup, LocalWebSocket: localWs, Root: r.Group("")})
	}

	// The MCP JSON-RPC transport stays in the core and is not gated by the
	// API group: it authenticates every call with a service token or a node
	// credential (plus IP allowlisting). It used to be mounted by the ai
	// builtin on the engine root.
	aimcp.InitRouter(r.Group(""))
}
