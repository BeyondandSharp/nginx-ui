package nginx_log

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// InitRouter registers all the nginx log related routes with their caller
// gates. Production core routes are registered explicitly in
// router/routers.go so the group middleware runs before the daemon dispatch;
// this entry point remains the shared route table for the gate audit that needs
// the real handlers without a module host. InitArtifactRouter below is the
// daemon registration of the same table without the caller gates.
func InitRouter(r *gin.RouterGroup) {
	initRouter(r, true)
}

// InitArtifactRouter registers the same handlers inside the log-store daemon.
// The caller gates are deliberately not repeated: the core applies
// RequireSecureSession before it dispatches the request, and the daemon only
// receives the authenticated caller identity as action data. Re-running the
// gate here would check a secure-session header the artifact never receives.
func InitArtifactRouter(r *gin.RouterGroup) {
	initRouter(r, false)
}

func initRouter(r *gin.RouterGroup, gateMutations bool) {
	r.GET("nginx_logs", GetLogList)
	// Legacy alias kept for clients that still post to the bare path.
	r.POST("nginx_log", GetNginxLogPage)
	r.POST("nginx_log/page", GetNginxLogPage)
	r.POST("nginx_log/analytics", RuntimeLogPageOnly, GetLogAnalytics)
	r.GET("nginx_log/entries", GetLogEntries)
	r.POST("nginx_log/search", AdvancedSearchLogs)
	r.GET("nginx_log/preflight", GetLogPreflight)
	r.POST("nginx_log/dashboard", GetDashboardAnalytics)
	r.POST("nginx_log/geo/world", GetWorldMapData)
	r.POST("nginx_log/geo/china", GetChinaMapData)
	r.POST("nginx_log/geo/china/city", GetChinaCityMapData)
	r.POST("nginx_log/geo/stats", GetGeoStats)

	// The index rebuild and the advanced-indexing switches are mutations. The
	// core keeps the secure-session step-up gate on its explicit route; the
	// artifact must not say no to an already-verified caller.
	guarded := func(handler gin.HandlerFunc) []gin.HandlerFunc {
		handlers := []gin.HandlerFunc{RuntimeLogPageOnly}
		if gateMutations {
			handlers = append(handlers, middleware.RequireSecureSession())
		}
		return append(handlers, handler)
	}
	r.POST("nginx_log/index/rebuild", guarded(RebuildIndex)...)
	r.POST("nginx_log/settings/advanced_indexing/enable", guarded(EnableAdvancedIndexing)...)
	r.POST("nginx_log/settings/advanced_indexing/disable", guarded(DisableAdvancedIndexing)...)

	r.GET("nginx_log/settings/advanced_indexing/status", GetAdvancedIndexingStatus)
	r.GET("nginx_log/default_log_dir", GetDefaultLogDir)
}

func InitPublicRouter(r *gin.RouterGroup) {
	r.GET("nginx_log/geo/boundary/:filename", GetGeoBoundaryFile)
}

func InitWebSocketRouter(r *gin.RouterGroup) {
	r.GET("nginx_log", Log)
}
