package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// RestartWorker stops a module worker. The next action starts a fresh process.
func RestartWorker(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	state, err := nodemodule.RestartWorker(c.Request.Context(), node, client, c.Param("name"))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, state)
}
