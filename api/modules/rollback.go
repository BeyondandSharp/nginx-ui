package modules

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// Rollback activates the previous retained version of a runtime module.
func Rollback(c *gin.Context) {
	_, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	state, err := client.RollbackModule(c.Request.Context(), c.Param("name"))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, state)
}
