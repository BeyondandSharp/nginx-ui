package nginx_log

import (
	"net/http"
	"path/filepath"

	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the remaining log HTTP surface. Indexing lives on the
// node; the controller only serves raw access and the node index adapter.
func InitRouter(r *gin.RouterGroup) {
	r.GET("nginx_logs", GetLogList)
	r.POST("nginx_log", GetNginxLogPage)
	r.POST("nginx_log/page", GetNginxLogPage)
	r.POST("nginx_log/search", AdvancedSearchLogs)
	r.POST("nginx_log/analytics", GetLogAnalytics)
	r.GET("nginx_log/entries", GetLogEntries)
	r.GET("nginx_log/preflight", GetLogPreflight)
	r.POST("nginx_log/dashboard", GetDashboardAnalytics)
	r.POST("nginx_log/geo/world", GetWorldMapData)
	r.POST("nginx_log/geo/china", GetChinaMapData)
	r.POST("nginx_log/geo/china/city", GetChinaCityMapData)
	r.POST("nginx_log/geo/stats", GetGeoStats)
	r.POST("nginx_log/index/rebuild", middleware.RequireSecureSession(), RebuildIndex)
	r.POST("nginx_log/settings/advanced_indexing/enable", middleware.RequireSecureSession(), EnableAdvancedIndexing)
	r.POST("nginx_log/settings/advanced_indexing/disable", middleware.RequireSecureSession(), DisableAdvancedIndexing)
	r.GET("nginx_log/settings/advanced_indexing/status", GetAdvancedIndexingStatus)
	r.GET("nginx_log/default_log_dir", GetDefaultLogDir)
}

func GetDefaultLogDir(c *gin.Context) {
	path := nginx.GetAccessLogPath()
	c.JSON(http.StatusOK, gin.H{"access_log_dir": filepath.Dir(path)})
}

func InitPublicRouter(r *gin.RouterGroup) {
	r.GET("nginx_log/geo/boundary/:filename", GetGeoBoundaryFile)
}

func InitWebSocketRouter(r *gin.RouterGroup) {
	r.GET("nginx_log", Log)
}
