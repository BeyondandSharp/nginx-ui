package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/gin-gonic/gin"
)

// Storage returns the registered storage collections, grants and missing
// grants. It is a read-only view for operators; writes go through the modules.
func Storage(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"storage": storage.DefaultBroker().Snapshot()})
}
