package nginx

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// loadedModules returns the nginx modules of the selected node. A remote node
// reports them in its core info; a local core parses the nginx binary.
func loadedModules(c *gin.Context, refresh bool) ([]*nginx.Module, error) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nil, err
	}
	if nodemodule.IsRemote(node) {
		info, err := client.Info(c.Request.Context())
		if err != nil {
			return nil, err
		}
		modules := make([]*nginx.Module, 0, len(info.Nginx.Modules))
		for _, name := range info.Nginx.Modules {
			modules = append(modules, &nginx.Module{Name: name, Loaded: true})
		}
		return modules, nil
	}
	if refresh {
		nginx.ClearModulesCache()
	}
	modules := nginx.GetModules()
	list := make([]*nginx.Module, 0, modules.Len())
	for _, module := range modules.AllFromFront() {
		list = append(list, module)
	}
	return list, nil
}

func GetModules(c *gin.Context) {
	modules, err := loadedModules(c, false)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, modules)
}

// RefreshModulesCache clears and rebuilds the nginx modules cache on demand.
// It returns the refreshed modules list for immediate use by the frontend.
func RefreshModulesCache(c *gin.Context) {
	modules, err := loadedModules(c, true)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "modules cache refreshed", "modules": modules})
}
