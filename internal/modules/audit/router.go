package auditmodule

import (
	"net/http"
	"strconv"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the audit read surface.
func InitRouter(r *gin.RouterGroup) {
	r.GET("audit/module-actions", AuditModuleActions)
	r.GET("audit/events", AuditEvents)
}

// AuditEvents lists recorded mutating requests, newest first. Optional
// filters: method, user_id, path (substring) and since (RFC 3339).
func AuditEvents(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	filter := Filter{
		Method: c.Query("method"),
		UserID: c.Query("user_id"),
		Path:   c.Query("path"),
	}
	if since := c.Query("since"); since != "" {
		parsed, err := time.Parse(time.RFC3339, since)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "since must be RFC 3339"})
			return
		}
		filter.Since = parsed
	}
	c.JSON(http.StatusOK, gin.H{"events": List(limit, filter)})
}

// AuditModuleActions lists controller records for sensitive module actions.
func AuditModuleActions(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	c.JSON(http.StatusOK, gin.H{"audits": moduleaudit.List(limit)})
}
