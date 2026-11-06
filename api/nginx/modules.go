package nginx

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

func GetModules(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		client, err := nodecontext.Agent(c)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		info, err := client.Info(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		modulesList := make([]*nginx.Module, 0, len(info.Nginx.Modules))
		for _, name := range info.Nginx.Modules {
			modulesList = append(modulesList, &nginx.Module{Name: name, Loaded: true})
		}
		c.JSON(http.StatusOK, modulesList)
		return
	}
	modules := nginx.GetModules()
	modulesList := make([]*nginx.Module, 0, modules.Len())
	for _, module := range modules.AllFromFront() {
		modulesList = append(modulesList, module)
	}
	c.JSON(http.StatusOK, modulesList)
}

// RefreshModulesCache clears and rebuilds the nginx modules cache on demand.
// It returns the refreshed modules list for immediate use by the frontend.
func RefreshModulesCache(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		client, err := nodecontext.Agent(c)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		info, err := client.Info(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		modulesList := make([]*nginx.Module, 0, len(info.Nginx.Modules))
		for _, name := range info.Nginx.Modules {
			modulesList = append(modulesList, &nginx.Module{Name: name, Loaded: true})
		}
		c.JSON(http.StatusOK, gin.H{"message": "modules cache refreshed", "modules": modulesList})
		return
	}
	// Clear cached modules to force re-parsing
	nginx.ClearModulesCache()

	// Rebuild modules cache immediately
	modules := nginx.GetModules()
	modulesList := make([]*nginx.Module, 0, modules.Len())
	for _, module := range modules.AllFromFront() {
		modulesList = append(modulesList, module)
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "modules cache refreshed",
		"modules": modulesList,
	})
}
