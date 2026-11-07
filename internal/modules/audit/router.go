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
}

// AuditModuleActions lists controller records for sensitive module actions.
func AuditModuleActions(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	c.JSON(http.StatusOK, gin.H{"audits": moduleaudit.List(limit)})
}
