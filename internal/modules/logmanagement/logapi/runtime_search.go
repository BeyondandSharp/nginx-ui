package nginx_log

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

// AdvancedSearchLogs forwards an advanced search to the log-index module of the
// selected node. The controller no longer keeps an index of its own.
func AdvancedSearchLogs(c *gin.Context) {
	var req AdvancedSearchRequest
	if !cosy.BindAndValid(c, &req) {
		return
	}
	raw, ok := runLogIndexRaw(c, "index.search", req)
	if !ok {
		c.JSON(http.StatusConflict, gin.H{"message": "the node log-index module is not available; install or enable it on the selected node"})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// GetDashboardAnalytics forwards the dashboard query to the node log-index
// module.
func GetDashboardAnalytics(c *gin.Context) {
	var req DashboardRequest
	if !cosy.BindAndValid(c, &req) {
		return
	}
	raw, ok := runLogIndexRaw(c, "index.dashboard", req)
	if !ok {
		c.JSON(http.StatusConflict, gin.H{"message": "the node log-index module is not available; install or enable it on the selected node"})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}
