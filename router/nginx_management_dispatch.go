package router

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/api/modules"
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

// nginxManagementNodeStrictEnv selects the fallback policy for a runtime node
// that does not have the nginx-management-node module. Strict is the default:
// the request answers 409 instead of silently touching the controller
// database. An explicit 0 keeps the transitional controller behaviour until
// every node is provisioned with the module.
const nginxManagementNodeStrictEnv = "NGINX_UI_NGINX_MGMT_NODE_STRICT"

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
// and forwards the runtime-node record/file surface to the node module.
type nginxManagementNodeDispatcher struct {
	run       nginxManagementActionRunner
	status    nginxManagementModuleStatus
	ensure    nginxManagementModuleEnsurer
	seed      nginxManagementNodeSeeder
	seedLocal nginxManagementLocalSeeder
	strict    func() bool

	// ensureMu guards ensureFailedAt: a failed install is retried only after
	// the backoff, so a node without room for the artifact does not receive a
	// full module upload on every page load.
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
	strict:    nginxManagementNodeStrict,
}

// nginxManagementDispatchDecision is who serves one nginx-management request.
type nginxManagementDispatchDecision int

const (
	// nginxManagementDispatchLocal streams the request to the local full
	// core's node module (the controller host is the local node).
	nginxManagementDispatchLocalNode nginxManagementDispatchDecision = iota
	// nginxManagementDispatchLocal keeps the pre-migration controller
	// artifact dispatch. It is the transitional local fallback when the local
	// module is not installed.
	nginxManagementDispatchLocal
	// nginxManagementDispatchNode forwards the request to the node module.
	nginxManagementDispatchNode
	// nginxManagementDispatchFallback runs the pre-migration controller
	// handler for a runtime node without the module.
	nginxManagementDispatchFallback
	// nginxManagementDispatchConflict answers 409 because a strict policy
	// refuses the controller fallback.
	nginxManagementDispatchConflict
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

// nginxManagementNodeStrict reports whether a missing node module is an error.
// The environment accepts the same falsy spellings as the rest of the core so
// an operator can keep the transitional controller behaviour with 0, false,
// off or no.
func nginxManagementNodeStrict() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(nginxManagementNodeStrictEnv))) {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// decide returns who serves the request. A non-runtime request is served by
// the controller artifact. A runtime request outside the dispatched prefix
// surface, or one whose module is absent under the non-strict policy, is
// served by the pre-migration controller handler.
func (d *nginxManagementNodeDispatcher) decide(c *gin.Context) (nginxManagementDispatchDecision, *model.Node, *agentclient.Client, error) {
	if !nodecontext.IsRuntime(c) {
		// Certificate issuance/import and the other excluded routes stay on the
		// controller even for the local node: the node module does not mount
		// them, so they keep the controller artifact path.
		if !middleware.NginxManagementNodeRoute(c.FullPath()) {
			return nginxManagementDispatchLocal, nil, nil, nil
		}
		return d.decideLocal(c), nil, nil, nil
	}
	if !middleware.NginxManagementNodeRoute(c.FullPath()) {
		return nginxManagementDispatchFallback, nil, nil, nil
	}
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nginxManagementDispatchFallback, nil, nil, err
	}
	ctx := c.Request.Context()
	state, ok := d.status(ctx, node, client, nodeseed.ModuleName)
	if !ok || !state.Installed || !state.Enabled || !state.Active {
		// The module is a capability provider: install or activate it on first
		// use, exactly like the other node capabilities (dns, acme, reboot).
		// A failed install leaves the missing state so the strict policy still
		// answers 409 instead of silently touching the controller database.
		if d.ensure != nil && d.ensureDue(node.ID) {
			if err := d.ensure(ctx, node, client, nodeseed.ModuleName); err != nil {
				d.recordEnsureFailure(node.ID)
				logger.Warnf("Install nginx-management-node on node %d: %v", node.ID, err)
			} else {
				d.clearEnsureFailure(node.ID)
				state, ok = d.status(ctx, node, client, nodeseed.ModuleName)
			}
		}
	}
	if !ok || !state.Installed || !state.Enabled || !state.Active {
		if d.strict() {
			return nginxManagementDispatchConflict, node, client, nil
		}
		return nginxManagementDispatchFallback, node, client, nil
	}
	return nginxManagementDispatchNode, node, client, nil
}

// decideLocal prefers the local full core's node module. The controller host is
// the local node (node key 0), so the request runs against the same node
// database the node uses. When the module is not installed, the transitional
// controller artifact keeps serving the request: the local node must stay
// manageable while the module rolls out, and the controller tables remain the
// fallback until every local deployment has the module.
func (d *nginxManagementNodeDispatcher) decideLocal(c *gin.Context) nginxManagementDispatchDecision {
	ctx := c.Request.Context()
	const localNodeID uint64 = 0
	state, ok := d.status(ctx, nil, nil, nodeseed.ModuleName)
	if ok && state.Installed && state.Enabled && state.Active {
		return nginxManagementDispatchLocalNode
	}
	if d.ensure != nil && d.ensureDue(localNodeID) {
		if err := d.ensure(ctx, nil, nil, nodeseed.ModuleName); err != nil {
			d.recordEnsureFailure(localNodeID)
			logger.Warnf("Install nginx-management-node on the local node: %v", err)
		} else {
			d.clearEnsureFailure(localNodeID)
			if state, ok = d.status(ctx, nil, nil, nodeseed.ModuleName); ok && state.Installed && state.Enabled && state.Active {
				return nginxManagementDispatchLocalNode
			}
		}
	}
	return nginxManagementDispatchLocal
}

// serveRoute runs the decision for one request. It runs after the group
// middleware (authentication, proxy node selection, caller gates), so a
// dispatched request has already been authenticated and the runtime node
// context is set.
func (d *nginxManagementNodeDispatcher) serveRoute(c *gin.Context, runtimeFallback gin.HandlerFunc) {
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
	case nginxManagementDispatchLocal:
		// The local module is not available: the transitional controller
		// artifact still serves the local node.
		modules.DispatchLegacy(c)
	case nginxManagementDispatchNode:
		d.serve(c, node, client)
	case nginxManagementDispatchConflict:
		abortNginxManagementNodeMissing(c)
	default:
		runtimeFallback(c)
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

// abortNginxManagementNodeMissing answers a runtime node that cannot serve the
// nginx-management surface under the strict policy.
func abortNginxManagementNodeMissing(c *gin.Context) {
	message := fmt.Sprintf(
		"nginx-management is not available on the selected node: the %s module is not installed, enabled or active. "+
			"Install the module on the node, or set %s=0 to keep the transitional controller behaviour.",
		nodeseed.ModuleName, nginxManagementNodeStrictEnv,
	)
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{
		"code": agentapi.CodeUnsupported, "message": message,
	})
}

// nginxManagementNodeOrFallback selects who serves one nginx-management
// record/file route. A local full core dispatches to the controller artifact
// as before. A runtime node dispatches to the nginx-management-node module
// after seeding its database; the pre-migration controller handler runs only
// for a route the module does not own or when the strict policy is disabled.
func nginxManagementNodeOrFallback(runtimeFallback gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		defaultNginxManagementNodeDispatcher.serveRoute(c, runtimeFallback)
	}
}
