package nginx_log

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

// RuntimeLogPageOnly keeps the raw log page available on a runtime node while
// refusing controller-side indexing, analytics and settings routes that would
// otherwise report the controller's own log data.
func RuntimeLogPageOnly(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{
			"code":    agentapi.CodeUnsupported,
			"message": "log indexing and analytics are not available on a runtime node",
		})
		return
	}
	c.Next()
}
