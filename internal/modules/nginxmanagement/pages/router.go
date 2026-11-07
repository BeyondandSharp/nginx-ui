package pages

import (
	"github.com/gin-gonic/gin"
)

// InitRouter initializes the pages routes
func InitRouter(r gin.IRouter) {
	// Register maintenance page route
	r.GET("/pages/maintenance", MaintenancePage)
	r.GET("/pages/maintenance/meta", MaintenanceMeta)
}
