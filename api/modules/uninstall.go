package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// Uninstall removes a module and its files from the selected node.
func Uninstall(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if err := nodemodule.Uninstall(c.Request.Context(), node, client, c.Param("name")); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if node != nil {
		ResetClaimCache(node.ID)
	}
	c.Status(http.StatusNoContent)
}
