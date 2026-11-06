package plugins

import "github.com/gin-gonic/gin"

// Rollback activates the previous retained version of a local plugin.
func Rollback(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(500, gin.H{"message": err.Error()})
		return
	}
	state, err := h.Rollback(c.Param("name"))
	if err != nil {
		c.JSON(400, gin.H{"message": err.Error()})
		return
	}
	c.JSON(200, pluginFromState(state))
}
