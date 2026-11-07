package auditmodule

import (
	"net/http"
	"strconv"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the audit read surface.
func InitRouter(r *gin.RouterGroup) {
	r.GET("audit/module-actions", AuditModuleActions)
	r.GET("audit/events", AuditEvents)
}

// AuditEvents lists recorded mutating requests, newest first.
func AuditEvents(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	c.JSON(http.StatusOK, gin.H{"events": List(limit)})
}

// AuditModuleActions lists controller records for sensitive module actions.
func AuditModuleActions(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	c.JSON(http.StatusOK, gin.H{"audits": moduleaudit.List(limit)})
}
