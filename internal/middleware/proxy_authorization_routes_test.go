package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/api/event"
	modules "github.com/0xJacky/Nginx-UI/api/modules"
	"github.com/0xJacky/Nginx-UI/api/nginx"
	"github.com/0xJacky/Nginx-UI/api/system"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modules/acme"
	aimcp "github.com/0xJacky/Nginx-UI/internal/modules/ai/mcp"
	certstore "github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	dnsmodule "github.com/0xJacky/Nginx-UI/internal/modules/dns"
	"github.com/0xJacky/Nginx-UI/internal/modules/logmanagement/logapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/analytic"
	accesslist "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/access_list"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/config"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/ingress"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/sites"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/snippet"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/streams"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/template"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/upstream"
	nodesmodule "github.com/0xJacky/Nginx-UI/internal/modules/nodes"
	settingsmodule "github.com/0xJacky/Nginx-UI/internal/modules/settings"
	upgrademodule "github.com/0xJacky/Nginx-UI/internal/modules/upgrade"
	userapi "github.com/0xJacky/Nginx-UI/internal/modules/usersbase"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy/logger"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// registerMigratedNotifyRoutes mirrors the explicit notify routes in
// router/routers.go, including the mutation guards that now run before the
// module dispatch. Keep the two in sync so this audit covers the migrated
// prefixes.
func registerMigratedNotifyRoutes(group *gin.RouterGroup) {
	guarded := func(handler gin.HandlerFunc) []gin.HandlerFunc {
		return []gin.HandlerFunc{
			middleware.RequireInteractiveUser(),
			middleware.RequireSecureSession(),
			middleware.RejectInDemo(),
			handler,
		}
	}
	group.GET("notifications", modules.DispatchLegacy)
	group.GET("notifications/:id", modules.DispatchLegacy)
	group.DELETE("notifications/:id", modules.DispatchLegacy)
	group.DELETE("notifications", modules.DispatchLegacy)
	group.GET("external_notifies", modules.DispatchLegacy)
	group.GET("external_notifies/:id", modules.DispatchLegacy)
	group.POST("external_notifies", guarded(modules.DispatchLegacy)...)
	group.POST("external_notifies/:id", guarded(modules.DispatchLegacy)...)
	group.PUT("external_notifies/:id", guarded(modules.DispatchLegacy)...)
	group.PATCH("external_notifies/:id", guarded(modules.DispatchLegacy)...)
	group.DELETE("external_notifies/:id", guarded(modules.DispatchLegacy)...)
}

// registerMigratedBackupRoutes mirrors the explicit backup and auto-backup
// routes in router/routers.go. The archive download keeps its secure-session
// and demo gates ahead of the artifact dispatch, the auto-backup mutations keep
// the step-up gate, and the routes that reach an external endpoint keep the
// demo refusal.
func registerMigratedBackupRoutes(group *gin.RouterGroup) {
	group.GET("backup",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), modules.DispatchLegacy)
	group.GET("auto_backup", modules.DispatchLegacy)
	group.GET("auto_backup/:id", modules.DispatchLegacy)
	group.POST("auto_backup", middleware.RequireSecureSession(), modules.DispatchLegacy)
	group.POST("auto_backup/:id", middleware.RequireSecureSession(), modules.DispatchLegacy)
	group.DELETE("auto_backup/:id", middleware.RequireSecureSession(), modules.DispatchLegacy)
	group.PATCH("auto_backup/:id",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), modules.DispatchLegacy)
	group.POST("auto_backup/:id/run",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), modules.DispatchLegacy)
	group.POST("auto_backup/test_s3",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), modules.DispatchLegacy)
}

// registerMigratedMetricsRoutes mirrors the explicit metric routes in
// router/routers.go: GET /api/node stays core-owned and the analytics prefix is
// served by the metrics-display artifact without extra caller gates.
func registerMigratedMetricsRoutes(group *gin.RouterGroup) {
	group.GET("node", analytic.GetNode)
	group.GET("analytic/init", modules.DispatchLegacy)
}

// registerMigratedSelfCheckRoutes mirrors the explicit selfcheck routes in
// router/routers.go. The regular API is served by the selfcheck artifact, the
// fix route keeps its secure-session gate ahead of the dispatch, and the
// runtime-node fallback is selected inside the handler wrapper.
func registerMigratedSelfCheckRoutes(group *gin.RouterGroup) {
	group.GET("self_check", modules.DispatchLegacy)
	group.GET("self_check/timeout", modules.DispatchLegacy)
	group.POST("self_check/:name/fix", middleware.RequireSecureSession(), modules.DispatchLegacy)
}

// registerMigratedLogRoutes mirrors the explicit log HTTP routes in
// router/routers.go. The log-store daemon serves them, the runtime-page refusal
// stays on the indexing and analytics mutations, and the three index switches
// keep their secure-session step-up gate ahead of the dispatch.
func registerMigratedLogRoutes(group *gin.RouterGroup) {
	group.GET("nginx_logs", modules.DispatchLegacy)
	group.POST("nginx_log", modules.DispatchLegacy)
	group.POST("nginx_log/page", modules.DispatchLegacy)
	group.POST("nginx_log/analytics", nginx_log.RuntimeLogPageOnly, modules.DispatchLegacy)
	group.GET("nginx_log/entries", modules.DispatchLegacy)
	group.POST("nginx_log/search", modules.DispatchLegacy)
	group.GET("nginx_log/preflight", modules.DispatchLegacy)
	group.POST("nginx_log/dashboard", modules.DispatchLegacy)
	group.POST("nginx_log/geo/world", modules.DispatchLegacy)
	group.POST("nginx_log/geo/china", modules.DispatchLegacy)
	group.POST("nginx_log/geo/china/city", modules.DispatchLegacy)
	group.POST("nginx_log/geo/stats", modules.DispatchLegacy)
	group.POST("nginx_log/index/rebuild",
		nginx_log.RuntimeLogPageOnly, middleware.RequireSecureSession(), modules.DispatchLegacy)
	group.POST("nginx_log/settings/advanced_indexing/enable",
		nginx_log.RuntimeLogPageOnly, middleware.RequireSecureSession(), modules.DispatchLegacy)
	group.POST("nginx_log/settings/advanced_indexing/disable",
		nginx_log.RuntimeLogPageOnly, middleware.RequireSecureSession(), modules.DispatchLegacy)
	group.GET("nginx_log/settings/advanced_indexing/status", modules.DispatchLegacy)
	group.GET("nginx_log/default_log_dir", modules.DispatchLegacy)
}

// registerMigratedAIRoutes mirrors the explicit AI session routes in
// router/routers.go. The LLM completion, model and title routes are
// controller-local (no Proxy), so they are outside the proxy authorization
// surface; the session routes are proxied and carry no extra caller gates,
// matching the builtin handlers.
func registerMigratedAIRoutes(group *gin.RouterGroup) {
	group.GET("llm_sessions", modules.DispatchLegacy)
	group.GET("llm_sessions/:session_id", modules.DispatchLegacy)
	group.POST("llm_sessions", modules.DispatchLegacy)
	group.PUT("llm_sessions/:session_id", modules.DispatchLegacy)
	group.DELETE("llm_sessions/:session_id", modules.DispatchLegacy)
	group.POST("llm_sessions/:session_id/duplicate", modules.DispatchLegacy)
	group.GET("llm_messages", modules.DispatchLegacy)
	group.POST("llm_messages", modules.DispatchLegacy)
}

// registerMigratedNodesRoutes mirrors the explicit nodes and namespace routes
// in router/routers.go. Pairing and the reads keep the group authentication,
// the administrator surface keeps the interactive-user and secure-session
// gates, and the remaining mutations keep the secure-session gate. The host
// reboot control stays out of this generic route audit, exactly like the
// builtin mount did, because its proxy policy is the handler's own runtime-node
// check.
func registerMigratedNodesRoutes(group *gin.RouterGroup) {
	wrap := modules.DispatchNodesLegacy

	group.POST("node/pair/upgrade", wrap)
	group.GET("nodes", wrap)
	group.GET("node_inventory_summary", wrap)
	group.GET("nodes/:id", wrap)

	admin := group.Group("", middleware.RequireInteractiveUser(), middleware.RequireSecureSession())
	admin.POST("nodes", wrap)
	admin.POST("nodes/:id", wrap)
	admin.PATCH("nodes/:id", wrap)
	admin.DELETE("nodes/:id", wrap)
	admin.POST("nodes/load_from_settings", wrap)
	admin.GET("nodes/:id/secret", wrap)
	admin.GET("nodes/:id/credentials", wrap)
	admin.POST("nodes/:id/credentials/rotate", wrap)
	admin.POST("nodes/:id/auth-upgrade/retry", wrap)
	admin.GET("node/credentials", wrap)
	admin.DELETE("node/credentials/:credential_id", wrap)

	group.POST("node/credentials/:credential_id/rotation", wrap)
	group.POST("node/credentials/:credential_id/rotation/confirm", wrap)

	mutations := group.Group("", middleware.RequireSecureSession())
	mutations.POST("nodes/reload_nginx", wrap)
	mutations.POST("nodes/restart_nginx", wrap)
	mutations.POST("nodes/sync", wrap)
	mutations.POST("namespace/sync", wrap)
	mutations.POST("namespaces/:id/sync", wrap)
	mutations.POST("namespaces", wrap)
	mutations.POST("namespaces/:id", wrap)
	mutations.DELETE("namespaces/:id", wrap)
	mutations.POST("namespaces/:id/recover", wrap)
	mutations.POST("namespaces/order", wrap)

	group.GET("namespaces", wrap)
	group.GET("namespaces/:id", wrap)
}

// registerMigratedMetricsWebSocketRoutes mirrors the migrated analytics and

// selfcheck WebSocket routes in router/routers.go. A WebSocket handshake cannot
// carry an Authorization header, so the AuthRequiredWS group is the only gate.
func registerMigratedMetricsWebSocketRoutes(group *gin.RouterGroup) {
	group.GET("analytic", modules.DispatchLegacyWS)
	group.GET("analytic/intro", modules.DispatchLegacyWS)
	group.GET("analytic/nodes", modules.DispatchLegacyWS)
	group.GET("self_check/websocket", modules.DispatchLegacyWS)
}

// registerMigratedUpgradeRoutes mirrors the upgrade discovery routes in
// router/routers.go. The upgrade execution WebSocket is core-owned, so it is
// not part of the artifact dispatch.
func registerMigratedUpgradeRoutes(group *gin.RouterGroup) {
	group.GET("upgrade/release", modules.DispatchLegacy)
	group.GET("upgrade/current", modules.DispatchLegacy)
	group.GET("upgrade/channel", modules.DispatchLegacy)
	group.POST("upgrade/channel", modules.DispatchLegacy)
}

// registerCoreUpgradeWebSocketRoute mirrors the core-owned upgrade execution
// route in router/routers.go, including its pre-dispatch secure-session and
// demo guards.
func registerCoreUpgradeWebSocketRoute(group *gin.RouterGroup) {
	group.GET("upgrade/perform",
		middleware.RequireSecureSession(), middleware.RejectInDemo(), upgrademodule.PerformCoreUpgrade)
}

// registerMigratedHostSetupRoutes mirrors the explicit host setup routes in
// router/routers.go. The wizard group keeps the demo refusal and the
// secure-session step-up, the read-only preview and public-key reader stay on
// that weaker gate (the reader applies its own conditional two-factor check),
// and every mutation keeps the verified two-factor gate ahead of the artifact
// dispatch.
func registerMigratedHostSetupRoutes(group *gin.RouterGroup) {
	hostSetup := group.Group("host/setup",
		middleware.RejectInDemo(), middleware.RequireSecureSession())
	hostSetup.GET("preview", modules.DispatchLegacy)
	hostSetup.POST("preview", modules.DispatchLegacy)
	hostSetup.GET("publickey", modules.DispatchLegacy)

	verified := hostSetup.Group("", middleware.RequireVerifiedTwoFactorOrProxy(
		"Two-factor authentication is required to change the host SSH setup"))
	verified.POST("keypair", modules.DispatchLegacy)
	verified.DELETE("keypair", modules.DispatchLegacy)
	verified.GET("ssh-targets", modules.DispatchLegacy)
	verified.POST("connection", modules.DispatchLegacy)
	verified.POST("discover", modules.DispatchLegacy)
	verified.POST("diagnose", modules.DispatchLegacy)
	verified.POST("verify", modules.DispatchLegacy)
	verified.POST("host-key/scan", modules.DispatchLegacy)
	verified.POST("host-key/trust", modules.DispatchLegacy)
	verified.POST("host-key/replace", modules.DispatchLegacy)
	verified.DELETE("host-key", modules.DispatchLegacy)
}

// Handler names are inspected only in this registration audit. Runtime proxy
// authorization uses explicit method/full-path policy, never function names.
func TestProxyAuthorizationCoversRegisteredRouteGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logger.Init("fatal")
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Node{}))
	model.Use(db)
	query.SetDefault(db)
	t.Cleanup(func() { model.Use(nil) })
	for _, ws := range []bool{false, true} {
		router := gin.New()
		var handlerNames []string
		probe := func(c *gin.Context) {
			handlerNames = c.HandlerNames()
			c.Set("ProxyNodeID", "1")
			if c.GetHeader("X-Test-Principal") == "service" {
				c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{Scopes: []string{model.APITokenScopeWrite}})
			} else {
				c.Set("user", &model.User{EnabledTwoFA: true})
			}
			c.Next()
		}
		proxy := middleware.Proxy()
		if ws {
			proxy = middleware.ProxyWs()
		}
		group := router.Group("/api", probe, proxy)
		if ws {
			for _, register := range []func(*gin.RouterGroup){acme.InitIssuanceWebSocketRouter, certstore.InitWebSocketRouter, event.InitRouter, nginx_log.InitWebSocketRouter, sites.InitWebSocketRouter, upstream.InitWebSocketRouter, nginx.InitWebSocketRouter, nodesmodule.InitWebSocketRouter, registerMigratedMetricsWebSocketRoutes, registerCoreUpgradeWebSocketRoute} {
				register(group)
			}
		} else {
			settingsmodule.InitRouter(group)
			certstore.InitRouter(group)
			acme.InitRouter(group)
			for _, register := range []func(*gin.RouterGroup){userapi.InitManageUserRouter, nginx.InitRouter, sites.InitRouter, accesslist.InitRouter, snippet.InitRouter, streams.InitRouter, config.InitRouter, template.InitRouter, dnsmodule.InitRouter, system.InitPrivateRouter, aimcp.InitManagementRouter, registerMigratedNodesRoutes, registerMigratedHostSetupRoutes, registerMigratedNotifyRoutes, registerMigratedMetricsRoutes, registerMigratedSelfCheckRoutes, registerMigratedAIRoutes, registerMigratedUpgradeRoutes, registerMigratedBackupRoutes, registerMigratedLogRoutes, upstream.InitHTTPRouter, ingress.InitRouter} {
				register(group)
			}
		}
		count := 0
		for _, route := range router.Routes() {
			path := route.Path
			for _, segment := range strings.Split(path, "/") {
				if strings.HasPrefix(segment, ":") {
					path = strings.ReplaceAll(path, segment, "1")
				}
			}
			request := func(principal string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(route.Method, path, nil)
				req.Header.Set("X-Test-Principal", principal)
				res := httptest.NewRecorder()
				router.ServeHTTP(res, req)
				return res
			}
			// A missing target stops the proxy before a business handler can execute.
			userResponse := request("user")
			hasSecure, hasInteractive, hasVerified := false, false, false
			for _, name := range handlerNames {
				hasSecure = hasSecure || strings.Contains(name, "middleware.RequireSecureSession.")
				hasInteractive = hasInteractive || strings.Contains(name, "middleware.RequireInteractiveUser.")
				hasVerified = hasVerified || strings.Contains(name, "middleware.RequireVerifiedTwoFactorOrProxy.")
			}
			if !hasSecure && !hasVerified {
				require.NotEqual(t, http.StatusUnauthorized, userResponse.Code, "unexpected caller step-up policy for unguarded %s %s", route.Method, route.Path)
			}
			if hasSecure || hasVerified {
				count++
				require.Equal(t, http.StatusUnauthorized, userResponse.Code, "missing caller secure-session policy for %s %s", route.Method, route.Path)
			}
			if hasInteractive {
				require.Equal(t, http.StatusForbidden, request("service").Code, "missing caller interactive policy for %s %s", route.Method, route.Path)
			} else if hasVerified {
				require.Equal(t, http.StatusUnauthorized, request("service").Code, "missing caller verified-two-factor policy for %s %s", route.Method, route.Path)
			}
		}
		require.Greater(t, count, 0, "no guarded routes audited (websocket=%v)", ws)
	}
}
