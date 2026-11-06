package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/gin-gonic/gin"
)

// Features returns the frontend feature flags derived from enabled runtime
// modules. Hiding is a UX hint; backend module checks remain authoritative.
func Features(c *gin.Context) {
	_, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	result := map[string]bool{}
	for _, module := range agentmodules.List(c.Request.Context(), client) {
		for _, feature := range module.Features {
			if _, exists := result[feature]; !exists {
				result[feature] = false
			}
			if module.Enabled && module.Active {
				result[feature] = true
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"features": result})
}
