package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

// GetSettings returns the schema and effective values of a module hosted by
// this core.
func GetSettings(c *gin.Context) {
	if settingsUnsupported(c) {
		return
	}
	schema, values, ok := plugins.LocalModuleSettings(c.Param("name"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"message": "module not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"settings": schema, "values": values})
}

// UpdateSettings validates and saves the user values of a module.
func UpdateSettings(c *gin.Context) {
	if settingsUnsupported(c) {
		return
	}
	var request struct {
		Values map[string]string `json:"values" binding:"required"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := plugins.SaveLocalModuleSettings(c.Param("name"), request.Values); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	schema, values, _ := plugins.LocalModuleSettings(c.Param("name"))
	c.JSON(http.StatusOK, gin.H{"settings": schema, "values": values})
}

func settingsUnsupported(c *gin.Context) bool {
	if !nodecontext.IsRuntime(c) {
		return false
	}
	c.JSON(http.StatusConflict, gin.H{
		"code":    agentapi.CodeUnsupported,
		"message": "module settings are available on the core that hosts the module",
	})
	return true
}
