package router

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/audit"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy/logger"
)

// maxNginxManagementNodeBody bounds the request body forwarded to the node
// module. Configuration saves travel through the same action, so the limit
// matches the module dispatcher in api/modules.
const maxNginxManagementNodeBody = 16 << 20

// nginxManagementActionRunner runs one module action. nodemodule.Run is the
// production implementation; tests provide a fake.
type nginxManagementActionRunner func(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error)

// nginxManagementModuleStatus reads one module state on a node.
type nginxManagementModuleStatus func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) (agentapi.ModuleState, bool)

// nginxManagementModuleEnsurer installs or activates the node module.
type nginxManagementModuleEnsurer func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// nginxManagementNodeSeeder runs the node seed before the first request.
type nginxManagementNodeSeeder func(ctx context.Context, node *model.Node, client *agentclient.Client) error

// nginxManagementLocalSeeder runs the local full-core seed before the first
// request. The local node is the controller, so no node row is involved.
type nginxManagementLocalSeeder func(ctx context.Context) error

// nginxManagementNodeDispatcher decides who serves one nginx-management route
// and forwards the record/file surface to the node module.
type nginxManagementNodeDispatcher struct {
	run       nginxManagementActionRunner
	status    nginxManagementModuleStatus
	ensure    nginxManagementModuleEnsurer
	seed      nginxManagementNodeSeeder
	seedLocal nginxManagementLocalSeeder

	// ensureMu guards ensureFailedAt: a failed install is retried only after
	// the backoff, so a node without room for the artifact does not receive a
	// full module upload on every request.
	ensureMu       sync.Mutex
	ensureFailedAt map[uint64]time.Time
}

// nginxManagementEnsureRetryDelay bounds how often a failed module install is
// attempted for one node.
const nginxManagementEnsureRetryDelay = time.Minute

// defaultNginxManagementNodeDispatcher is the production dispatcher. It is a
// var so tests can swap the decision inputs without an agent.
var defaultNginxManagementNodeDispatcher = &nginxManagementNodeDispatcher{
	run:       nodemodule.Run,
	status:    nodemodule.Status,
	ensure:    nodemodule.Ensure,
	seed:      nodeseed.EnsureNodeSeeded,
	seedLocal: nodeseed.EnsureLocalSeeded,
}

// nginxManagementDispatchDecision is who serves one nginx-management request.
type nginxManagementDispatchDecision int

const (
	// nginxManagementDispatchLocalNode streams the request to the local full
	// core's node module (the controller host is the local node).
	nginxManagementDispatchLocalNode nginxManagementDispatchDecision = iota
	// nginxManagementDispatchNode forwards the request to the selected runtime
	// node's module.
	nginxManagementDispatchNode
	// nginxManagementDispatchCore runs the core handler of a route the module
	// does not own (certificate issuance/import, ingress reads, the stateful
	// navigation snapshots).
	nginxManagementDispatchCore
	// nginxManagementDispatchUnavailable answers 409: the module owns the
	// feature, so a missing module makes the feature unavailable. There is no
	// controller database fallback.
	nginxManagementDispatchUnavailable
)

// ensureDue reports whether a module install may run for nodeID now. A nil
// map (test dispatcher or first request) means due.
func (d *nginxManagementNodeDispatcher) ensureDue(nodeID uint64) bool {
	d.ensureMu.Lock()
	defer d.ensureMu.Unlock()
	failedAt, ok := d.ensureFailedAt[nodeID]
	return !ok || time.Since(failedAt) >= nginxManagementEnsureRetryDelay
}

// recordEnsureFailure starts the retry backoff for a failed install.
func (d *nginxManagementNodeDispatcher) recordEnsureFailure(nodeID uint64) {
	d.ensureMu.Lock()
	defer d.ensureMu.Unlock()
	if d.ensureFailedAt == nil {
		d.ensureFailedAt = make(map[uint64]time.Time)
	}
	d.ensureFailedAt[nodeID] = time.Now()
}

// clearEnsureFailure removes the backoff after a successful install.
func (d *nginxManagementNodeDispatcher) clearEnsureFailure(nodeID uint64) {
	d.ensureMu.Lock()
	defer d.ensureMu.Unlock()
	delete(d.ensureFailedAt, nodeID)
}

// decide returns who serves the request. Routes the module does not own run
// their core handler. Every route the module owns is executed by the module on
// the selected node (the local host for a local full core); a missing module
// makes the feature unavailable instead of falling back to the controller
// database.
func (d *nginxManagementNodeDispatcher) decide(c *gin.Context) (nginxManagementDispatchDecision, *model.Node, *agentclient.Client, error) {
	if !middleware.NginxManagementNodeRoute(c.FullPath()) {
		return nginxManagementDispatchCore, nil, nil, nil
	}
	if !nodecontext.IsRuntime(c) {
		return d.decideLocal(c), nil, nil, nil
	}
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nginxManagementDispatchUnavailable, nil, nil, err
	}
	if !d.moduleActive(c, node, client) {
		return nginxManagementDispatchUnavailable, node, client, nil
	}
	return nginxManagementDispatchNode, node, client, nil
}

// decideLocal asks the local module host, which runs the same module for the
// local node (node key 0). A missing module is unavailable: the controller
// tables are not a fallback.
func (d *nginxManagementNodeDispatcher) decideLocal(c *gin.Context) nginxManagementDispatchDecision {
	if d.moduleActive(c, nil, nil) {
		return nginxManagementDispatchLocalNode
	}
	return nginxManagementDispatchUnavailable
}

// moduleActive ensures the module is installed on first use, then reports
// whether it is installed, enabled and active. A failed install starts the
// retry backoff so a node without the artifact is not retried on every request.
func (d *nginxManagementNodeDispatcher) moduleActive(c *gin.Context, node *model.Node, client *agentclient.Client) bool {
	ctx := c.Request.Context()
	state, ok := d.status(ctx, node, client, nodeseed.ModuleName)
	if ok && state.Installed && state.Enabled && state.Active {
		return true
	}
	var nodeID uint64
	if node != nil {
		nodeID = node.ID
	}
	if d.ensure != nil && d.ensureDue(nodeID) {
		if err := d.ensure(ctx, node, client, nodeseed.ModuleName); err != nil {
			d.recordEnsureFailure(nodeID)
			logger.Warnf("Install nginx-management-node on node %d: %v", nodeID, err)
			return false
		}
		d.clearEnsureFailure(nodeID)
		state, ok = d.status(ctx, node, client, nodeseed.ModuleName)
	}
	return ok && state.Installed && state.Enabled && state.Active
}

// serveRoute runs the decision for one request. It runs after the group
// middleware (authentication, proxy node selection, caller gates), so a
// dispatched request has already been authenticated and the runtime node
// context is set. coreHandler serves the routes the module does not own.
func (d *nginxManagementNodeDispatcher) serveRoute(c *gin.Context, coreHandler gin.HandlerFunc) {
	decision, node, client, err := d.decide(c)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{
			"code": http.StatusBadGateway, "message": err.Error(),
		})
		return
	}
	switch decision {
	case nginxManagementDispatchLocalNode:
		d.serveLocal(c)
	case nginxManagementDispatchNode:
		d.serve(c, node, client)
	case nginxManagementDispatchUnavailable:
		abortNginxManagementNodeMissing(c)
	default:
		coreHandler(c)
	}
}

// serve seeds the node database when needed and forwards the request to the
// node module. It never touches the controller database.
func (d *nginxManagementNodeDispatcher) serve(c *gin.Context, node *model.Node, client *agentclient.Client) {
	ctx := c.Request.Context()
	if d.seed != nil {
		if err := d.seed(ctx, node, client); err != nil {
			c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{
				"code":    http.StatusBadGateway,
				"message": "seed the nginx-management-node database: " + err.Error(),
			})
			return
		}
	}
	d.forward(c, node, client, nodeseed.NodeKey(node.ID))
}

// serveLocal forwards the request to the local full core's node module. The
// controller host is the local node, so the action runs against the local
// module host and the local node database (node key 0).
func (d *nginxManagementNodeDispatcher) serveLocal(c *gin.Context) {
	ctx := c.Request.Context()
	if d.seedLocal != nil {
		if err := d.seedLocal(ctx); err != nil {
			c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{
				"code":    http.StatusBadGateway,
				"message": "seed the local nginx-management-node database: " + err.Error(),
			})
			return
		}
	}
	d.forward(c, nil, nil, nodeseed.LocalNodeKey)
}

// forward reads the request into the module action and writes the module
// result back. The node and client are nil for the local module host.
func (d *nginxManagementNodeDispatcher) forward(c *gin.Context, node *model.Node, client *agentclient.Client, nodeKey string) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxNginxManagementNodeBody+1))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code": http.StatusBadRequest, "message": "read request body: " + err.Error(),
		})
		return
	}
	if len(body) > maxNginxManagementNodeBody {
		c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{
			"code":    http.StatusRequestEntityTooLarge,
			"message": "request body is too large for the node module",
		})
		return
	}
	params := map[string]any{
		"method":          c.Request.Method,
		"path":            c.Request.URL.Path,
		"query":           c.Request.URL.RawQuery,
		"body":            string(body),
		"read_only_token": internalmcp.IsReadOnlyServiceTokenRequest(c),
		"user":            nginxManagementUserID(c),
		"node_key":        nodeKey,
	}
	raw, err := d.run(c.Request.Context(), node, client, nodeseed.ModuleName, nodeseed.ActionHTTP, params)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{
			"code":    http.StatusBadGateway,
			"message": "nginx-management-node request failed: " + err.Error(),
		})
		return
	}
	writeNginxManagementNodeResponse(c, raw)
}

// writeNginxManagementNodeResponse maps the module result to the HTTP
// response. The module answers either the typed envelope (status, content
// type, headers and a body that may be base64) or the {ok:false,error} failure
// shape; anything else is written as a plain body.
func writeNginxManagementNodeResponse(c *gin.Context, raw []byte) {
	if err := nodeseed.ModuleActionError(raw); err != nil {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{
			"code": http.StatusBadGateway, "message": err.Error(),
		})
		return
	}
	modulehttp.Write(c, raw)
	sensitiveRequest, sensitiveResponse := modulehttp.Sensitivity(raw)
	if sensitiveRequest {
		audit.MarkSensitiveRequest(c)
	}
	if sensitiveResponse {
		audit.MarkSensitiveResponse(c)
	}
}

// nginxManagementUserID returns the authenticated caller id the module
// handlers resolve through middleware.CurrentUser. A service-token request has
// no user row, so the id stays zero.
func nginxManagementUserID(c *gin.Context) uint64 {
	value, ok := c.Get("user")
	if !ok {
		return 0
	}
	user, ok := value.(*model.User)
	if !ok || user == nil {
		return 0
	}
	return user.ID
}

// abortNginxManagementNodeMissing answers a request whose node module is not
// installed, enabled or active. The module owns the feature, so the answer is
// always "unavailable"; the controller database is never a fallback.
func abortNginxManagementNodeMissing(c *gin.Context) {
	message := fmt.Sprintf(
		"nginx-management is not available: the %s module is not installed, enabled or active on the selected node. "+
			"Install or enable the module to use this feature.",
		nodeseed.ModuleName,
	)
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{
		"code": agentapi.CodeUnsupported, "message": message,
	})
}

// nginxManagementNodeRoute selects who serves one nginx-management record/file
// route: the node module (local or runtime) for the routes it owns, its core
// handler for the remaining routes, and 409 when the module is unavailable.
func nginxManagementNodeRoute(coreHandler gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		defaultNginxManagementNodeDispatcher.serveRoute(c, coreHandler)
	}
}
