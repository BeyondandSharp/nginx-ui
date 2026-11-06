package plugins

import "github.com/gin-gonic/gin"

// RestartWorker stops a local module worker before its next action.
func RestartWorker(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(500, gin.H{"message": err.Error()})
		return
	}
	h.RestartWorker(c.Param("name"))
	c.Status(204)
}
