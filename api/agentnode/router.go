// Package agentnode hosts the controller-side handlers of the endpoints a
// standalone agent node serves.
//
// Routes are registered here, into internal/agentnode, and are only invoked
// when the node proxy has selected a node that is a standalone agent. A full
// Nginx UI node, a legacy agent node and the local instance keep using the
// original handlers.
package agentnode

import (
	"fmt"
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/cluster"
	eventapi "github.com/0xJacky/Nginx-UI/api/event"
	nginxapi "github.com/0xJacky/Nginx-UI/api/nginx"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/gin-gonic/gin"
)

// Register wires every route the controller answers itself for a standalone
// agent node. It is called from router.InitRouter before the proxied groups are
// built; it never adds a route to the engine, so every registration must
// correspond to an existing proxied route (the route-coverage test enforces
// this).
func Register() {
	registerSiteRoutes()
	registerUpstreamRoutes()
	registerCertRoutes()
	registerUpgradeRoutes()

	// The selected node's own node list is always the controller's list: an
	// agent has no database of nodes. Empty capability means the route needs no
	// agent primitive.
	agentnode.Register(http.MethodGet, "/api/nodes", "", cluster.GetNodeList)
	// The live event bus belongs to the controller: the standalone agent has
	// no event bus of its own, so the browser must reach this controller's bus
	// even while an agent node is selected.
	agentnode.Register(http.MethodGet, "/api/events", "", eventapi.Bus)
	// The nginx directive catalog is static data of this controller (the
	// configuration editor's autocomplete). The standalone agent has no such
	// route, so the editor would otherwise see a 404 while an agent node is
	// selected.
	agentnode.Register(http.MethodGet, "/api/nginx/directives", "", nginxapi.GetDirectives)
}

// EnsureCapability aborts the request with 501 unless the selected agent
// reports the primitive capability. capability is an agentproto constant such
// as agentproto.CapFiles; the UI capability mapping has already hidden routes
// the node cannot serve, so this only guards against a stale or misreporting
// agent.
func EnsureCapability(c *gin.Context, capability string) bool {
	node, ok := agentnode.NodeFromContext(c)
	if !ok {
		c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{
			"message": "this request is not served by an agent node",
		})
		return false
	}
	info, err := agentnode.InfoFor(c, node)
	if err != nil {
		agentnode.WriteError(c, err)
		return false
	}
	if !agentproto.Supports(info.Capabilities, capability) {
		c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{
			"message": fmt.Sprintf("this controller cannot do %s on node %s", capability, node.Name),
		})
		return false
	}
	return true
}
