package modules

import (
	"io"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

func routeMatches(routes []agentapi.ModuleRoute, method, path string) bool {
	for _, route := range routes {
		if strings.EqualFold(route.Method, method) && strings.Trim(route.Path, "/") == path {
			return true
		}
	}
	return false
}

// DispatchModuleAPI serves manifest-declared module routes under one stable
// prefix. Modules still receive the request through their HTTP action.
func DispatchModuleAPI(c *gin.Context) {
	path := strings.Trim(strings.TrimPrefix(c.Param("path"), "/"), "/")
	body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))

	for _, plugin := range plugins.LocalModuleRegistry() {
		if !plugin.Enabled || !routeMatches(plugin.Routes, c.Request.Method, path) {
			continue
		}
		raw, err := plugins.RunLocalHTTP(c.Request.Context(), plugin.Name, c.Request.Method, path, c.Request.URL.RawQuery, body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		modulehttp.Write(c, raw)
		return
	}

	if nodecontext.IsRuntime(c) {
		client, err := nodecontext.Agent(c)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		for _, module := range agentmodules.List(c.Request.Context(), client) {
			if !module.Enabled || !module.Active || module.Error != "" {
				continue
			}
			if !routeMatches(module.Routes, c.Request.Method, path) {
				continue
			}
			if len(module.Permissions) > 0 {
				allowed := false
				for _, permission := range module.Permissions {
					if permission == "http" || permission == "*" {
						allowed = true
						break
					}
				}
				if !allowed {
					c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the http permission"})
					return
				}
			}
			raw, err := client.RunModuleAction(c.Request.Context(), agentapi.ModuleActionRequest{
				Module: module.Name, Action: "http",
				Params: map[string]any{"method": c.Request.Method, "path": path, "query": c.Request.URL.RawQuery, "body": string(body)},
			})
			if err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
				return
			}
			modulehttp.Write(c, raw)
			return
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
}
