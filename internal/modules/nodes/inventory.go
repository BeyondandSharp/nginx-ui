package nodesmodule

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

type nodeInventorySummary struct {
	ID        uint64 `json:"id"`
	Name      string `json:"name"`
	Total     int    `json:"total"`
	Unmanaged int    `json:"unmanaged"`
	Drifted   int    `json:"drifted"`
	Error     string `json:"error,omitempty"`
}

// GetNodeInventorySummary reports how much of each runtime node's local
// inventory is unmanaged or drifted. It is read-only and best-effort per node.
func GetNodeInventorySummary(c *gin.Context) {
	db := model.UseDB()
	if db == nil {
		c.JSON(http.StatusOK, gin.H{"nodes": []any{}})
		return
	}
	var nodes []*model.Node
	if err := db.Where("kind = ? AND enabled = ?", model.NodeKindRuntime, true).Find(&nodes).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	result := make([]nodeInventorySummary, 0, len(nodes))
	for _, node := range nodes {
		summary := nodeInventorySummary{ID: node.ID, Name: node.Name}
		client, err := agentclient.New(node)
		if err == nil {
			inventory, inventoryErr := client.Inventory(c.Request.Context())
			err = inventoryErr
			if err == nil && inventory != nil {
				for _, entry := range inventory.Entries {
					summary.Total++
					if !entry.Managed {
						summary.Unmanaged++
					}
					if entry.Drifted {
						summary.Drifted++
					}
				}
			}
		}
		if err != nil {
			summary.Error = err.Error()
		}
		result = append(result, summary)
	}
	c.JSON(http.StatusOK, gin.H{"nodes": result})
}
