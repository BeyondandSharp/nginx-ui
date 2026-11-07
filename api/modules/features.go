package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// coreFeatures are the capabilities the core still implements itself. A module
// that declares the same feature owns it once installed.
var coreFeatures = []string{
	"dashboard", "nginx_log", "terminal", "dns", "certificates", "selfcheck", "nginx_control",
}

// featureMap resolves the feature flags of the node selected for this request.
// Hiding a page is a UX hint; module checks in the handlers stay authoritative.
func featureMap(c *gin.Context) (map[string]bool, bool) {
	if !nodecontext.IsRuntime(c) {
		features := make(map[string]bool, len(coreFeatures))
		for _, feature := range coreFeatures {
			features[feature] = true
		}
		for feature, enabled := range plugins.LocalFeatureState() {
			features[feature] = enabled
		}
		return features, true
	}
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return nil, false
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return nil, false
	}
	result := map[string]bool{}
	for _, module := range modules {
		for _, feature := range module.Features {
			if _, exists := result[feature]; !exists {
				result[feature] = false
			}
			if module.Enabled && module.Active {
				result[feature] = true
			}
		}
	}
	// The page is rendered by this core even when a remote node is selected, so
	// a local display module keeps its UI feature authoritative.
	for feature, enabled := range plugins.LocalUIFeatureState() {
		result[feature] = enabled
	}
	return result, true
}

// Features returns the feature flags derived from the enabled modules.
func Features(c *gin.Context) {
	features, ok := featureMap(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"features": features})
}
