package geoliteapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
	"github.com/pretty66/websocketproxy"
)

const ModuleName = "geolite"

// Status returns the node-local GeoLite database status.
func Status(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, node, client, ModuleName); err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": "geolite module is not available: " + err.Error()})
		return
	}
	raw, err := nodemodule.Run(ctx, node, client, ModuleName, "geolite.status", nil)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) == nil && payload["error"] != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": payload["error"]})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// ProxyDownload relays the download WebSocket to a runtime agent's geolite
// module. The local full core dispatches through the module gateway instead.
func ProxyDownload(c *gin.Context) {
	node, ok := nodecontext.Node(c)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, ModuleName); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	base, err := url.Parse(node.URL)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/agent/v1/modules/ws"
	base.RawQuery = url.Values{"module": {ModuleName}}.Encode()
	if base.Scheme == "https" {
		base.Scheme = "wss"
	} else {
		base.Scheme = "ws"
	}
	proxy, err := websocketproxy.NewProxy(base.String(), func(r *http.Request) error {
		r.Header.Del("X-Node-ID")
		query := r.URL.Query()
		query.Del("x_node_id")
		query.Del("token")
		query.Set("module", ModuleName)
		r.URL.RawQuery = query.Encode()
		return nodeauth.SignWebSocketHeaders(node, r.URL.String(), r.Header)
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	proxy.Proxy(c.Writer, c.Request)
}
