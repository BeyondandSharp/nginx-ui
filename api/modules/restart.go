package modules

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// RestartWorker stops a runtime module's persistent worker. The next action
// starts a fresh process.
func RestartWorker(c *gin.Context) {
	_, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	state, err := client.RestartModuleWorker(c.Request.Context(), c.Param("name"))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, state)
}
