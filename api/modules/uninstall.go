package modules

import (
	"net/http"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// Uninstall removes a module and its files from the selected node. Purging the
// private data directory is local-only: a runtime node reports only the target
// state and has no purge contract yet.
func Uninstall(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	purge := c.Query("purge") == "true"
	if purge && node != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "purging module data is not supported on a remote node"})
		return
	}
	cascade := c.Query("cascade") == "true"
	name := c.Param("name")
	removed, err := nodemodule.UninstallWith(c.Request.Context(), node, client, name, cascade)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if node != nil {
		ResetClaimCache(node.ID)
	}
	if purge {
		purged := removed
		if len(purged) == 0 {
			purged = []string{name}
		}
		for _, moduleName := range purged {
			if purgeErr := plugins.PurgeModuleData(moduleName); purgeErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": purgeErr.Error()})
				return
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"removed": removed, "purged": purge})
}
