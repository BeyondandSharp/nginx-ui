package nodeupgrade

import (
	"encoding/json"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

const ModuleName = "agent-upgrade"

type Request struct {
	NodeID uint64 `json:"node_id" binding:"required"`
	URL    string `json:"url" binding:"required"`
	SHA256 string `json:"sha256" binding:"required"`
}

// Upgrade replaces the agent binary on one runtime node through the node-side
// agent-upgrade module. The controller only supplies the release URL and digest.
func Upgrade(c *gin.Context) {
	var req Request
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	db := model.UseDB()
	if db == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "database is unavailable"})
		return
	}
	var node model.Node
	if err := db.First(&node, req.NodeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "node not found"})
		return
	}
	if node.Kind != model.NodeKindRuntime {
		c.JSON(http.StatusBadRequest, gin.H{"message": "agent upgrade only applies to runtime nodes"})
		return
	}
	client, err := agentclient.New(&node)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, &node, client, ModuleName); err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": "agent-upgrade module is not available: " + err.Error()})
		return
	}
	raw, err := nodemodule.Run(ctx, &node, client, ModuleName, "agent.upgrade", map[string]any{
		"url": req.URL, "sha256": req.SHA256,
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) == nil {
		if message, ok := result["error"].(string); ok && message != "" {
			c.JSON(http.StatusBadGateway, gin.H{"message": message})
			return
		}
		c.JSON(http.StatusOK, result)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}
