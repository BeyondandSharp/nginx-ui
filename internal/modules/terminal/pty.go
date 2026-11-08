package terminalmodule

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
	"github.com/pretty66/websocketproxy"
)

// Pty proxies the terminal to the terminal-node duplex module of the selected
// runtime agent.
//
// The controller-local PTY moved into the terminal controller artifact, so this
// handler only runs for a runtime (minimal-agent) node: it has no module host,
// and the agent's terminal-node module owns the PTY there. The route wrapper in
// router/routers.go selects between this proxy and the artifact; the caller
// gates and the demo refusal stay with the core route.
func Pty(c *gin.Context) {
	if !nodecontext.IsRuntime(c) {
		// Defensive: without a runtime node the artifact serves the request.
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return
	}
	proxyRuntimePty(c)
}

func proxyRuntimePty(c *gin.Context) {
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
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "terminal-node"); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	base, err := url.Parse(node.URL)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/agent/v1/modules/ws"
	base.RawQuery = url.Values{"module": {"terminal-node"}}.Encode()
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
		query.Set("module", "terminal-node")
		r.URL.RawQuery = query.Encode()
		return nodeauth.SignWebSocketHeaders(node, r.URL.String(), r.Header)
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	proxy.Proxy(c.Writer, c.Request)
}
