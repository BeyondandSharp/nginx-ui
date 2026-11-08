package nodesmodule

import (
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeinventory"
	"github.com/gin-gonic/gin"
)

// NodeInventorySummary is the JSON view shared with the inventory scanner.
type NodeInventorySummary = nodeinventory.Summary

// GetNodeInventorySummary reports the cached or freshly scanned summary.
func GetNodeInventorySummary(c *gin.Context) {
	if c.Query("refresh") != "true" {
		if nodes, updated, ok := nodeinventory.Cached(); ok {
			c.JSON(http.StatusOK, gin.H{"nodes": nodes, "updated_at": updated})
			return
		}
	}
	nodes := nodeinventory.Scan(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"nodes": nodes, "updated_at": time.Now()})
}
