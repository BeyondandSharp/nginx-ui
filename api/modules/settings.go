package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// GetSettings returns the schema and effective values of a module on the
// selected node.
func GetSettings(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	payload, found, err := nodemodule.Settings(c.Request.Context(), node, client, c.Param("name"))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"message": "module not found"})
		return
	}
	c.JSON(http.StatusOK, payload)
}

// UpdateSettings validates and saves the user values of a module on the
// selected node.
func UpdateSettings(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	var request struct {
		Values map[string]string `json:"values" binding:"required"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	payload, err := nodemodule.SaveSettings(c.Request.Context(), node, client, c.Param("name"), request.Values)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, payload)
}
