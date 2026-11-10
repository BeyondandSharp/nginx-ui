package nodebackup

import (
	"encoding/json"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

const ModuleName = "backup-node"

type Request struct {
	NodeID uint64         `json:"node_id" binding:"required"`
	Action string         `json:"action" binding:"required"`
	Name   string         `json:"name,omitempty"`
	Paths  []string       `json:"paths,omitempty"`
	Extra  map[string]any `json:"extra,omitempty"`
}

// Execute runs one backup node action against a runtime node.
func Execute(c *gin.Context) {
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
		c.JSON(http.StatusBadRequest, gin.H{"message": "node backup only applies to runtime nodes"})
		return
	}
	client, err := agentclient.New(&node)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, &node, client, ModuleName); err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": "backup-node module is not available: " + err.Error()})
		return
	}
	params := map[string]any{"paths": req.Paths, "name": req.Name}
	for key, value := range req.Extra {
		params[key] = value
	}
	raw, err := nodemodule.Run(ctx, &node, client, ModuleName, req.Action, params)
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
