package modules

import (
	"io"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/audit"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

// HTTPProxy serves a module page or API through the module host of the
// selected node. It works for a core-hosted module and for a remote node, so a
// menu a module declares renders wherever the module runs.
func HTTPProxy(c *gin.Context) {
	name := c.Param("name")
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, node, client, name); err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
		return
	}
	allowed, err := nodemodule.Permission(ctx, node, client, name, "http")
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the http permission"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
	result, err := nodemodule.Run(ctx, node, client, name, "http", map[string]any{
		"method": c.Request.Method,
		"path":   strings.TrimPrefix(c.Param("path"), "/"),
		"query":  c.Request.URL.RawQuery,
		"body":   string(body),
		// An artifact handler cannot read the Gin context. Forward the
		// service-token rule as data so a migrated module keeps hiding stored
		// secrets from a read-only token.
		"read_only_token": internalmcp.IsReadOnlyServiceTokenRequest(c),
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	modulehttp.Write(c, result)
	// The handler ran in another process, so the audit redaction markers it set
	// travel with the envelope and are applied to this request.
	if sensitiveRequest, sensitiveResponse := modulehttp.Sensitivity(result); sensitiveRequest || sensitiveResponse {
		if sensitiveRequest {
			audit.MarkSensitiveRequest(c)
		}
		if sensitiveResponse {
			audit.MarkSensitiveResponse(c)
		}
	}
}
