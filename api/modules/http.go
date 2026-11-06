package modules

import (
	"io"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/gin-gonic/gin"
)

// HTTPProxy lets a runtime module serve a controller-visible HTTP API through
// its module action handler. Modules declare the "http" permission; legacy
// modules without permissions remain allowed for compatibility.
func HTTPProxy(c *gin.Context) {
	_, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	name := c.Param("name")
	state, err := client.ModuleStatusNamed(c.Request.Context(), name)
	if err != nil || !state.Enabled || !state.Active {
		c.JSON(http.StatusConflict, gin.H{"message": "module is not enabled"})
		return
	}
	if len(state.Permissions) > 0 {
		allowed := false
		for _, permission := range state.Permissions {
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
	body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
	result, err := client.RunModuleAction(c.Request.Context(), agentapi.ModuleActionRequest{
		Module: name,
		Action: "http",
		Params: map[string]any{
			"method": c.Request.Method,
			"path":   strings.TrimPrefix(c.Param("path"), "/"),
			"query":  c.Request.URL.RawQuery,
			"body":   string(body),
		},
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	modulehttp.Write(c, result)
}
