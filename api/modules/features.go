package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

// Features returns the frontend feature flags derived from enabled runtime
// modules. Hiding is a UX hint; backend module checks remain authoritative.
func Features(c *gin.Context) {
	if !nodecontext.IsRuntime(c) {
		features := map[string]bool{
			"dashboard": true, "nginx_log": true, "terminal": true,
			"dns": true, "certificates": true, "selfcheck": true, "nginx_control": true,
		}
		for feature, enabled := range plugins.LocalFeatureState() {
			features[feature] = enabled
		}
		c.JSON(http.StatusOK, gin.H{"features": features})
		return
	}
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
