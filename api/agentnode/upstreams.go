package agentnode

import (
	"errors"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/0xJacky/Nginx-UI/internal/upstream/convert"
	"github.com/0xJacky/Nginx-UI/internal/upstream/managed"
	"github.com/0xJacky/Nginx-UI/internal/upstream/serverstate"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

// registerUpstreamRoutes registers the managed upstream, socket and
// availability endpoints the controller answers itself for a standalone agent
// node. Every route here corresponds to one the node proxy already mounts; the
// upstream files are generated on the controller and written through the
// agent's files/apply primitive.
func registerUpstreamRoutes() {
	agentnode.Register(http.MethodGet, "/api/upstreams", agentnode.UICapUpstream, handleUpstreamList)
	agentnode.Register(http.MethodGet, "/api/upstreams/:name", agentnode.UICapUpstream, handleUpstreamGet)
	agentnode.Register(http.MethodPost, "/api/upstreams", agentnode.UICapUpstream, handleUpstreamCreate)
	agentnode.Register(http.MethodPost, "/api/upstreams/:name", agentnode.UICapUpstream, handleUpstreamUpdate)
	agentnode.Register(http.MethodDelete, "/api/upstreams/:name", agentnode.UICapUpstream, handleUpstreamDelete)

	agentnode.Register(http.MethodPost, "/api/upstream/preview", agentnode.UICapUpstream, handleUpstreamPreview)
	agentnode.Register(http.MethodPost, "/api/upstream/server_state", agentnode.UICapUpstream, handleServerState)
	agentnode.Register(http.MethodPost, "/api/upstream/convert", agentnode.UICapUpstream, handleConvert)

	agentnode.Register(http.MethodGet, "/api/upstream/availability", agentnode.UICapUpstream, handleAvailability)
	agentnode.Register(http.MethodGet, "/api/upstream/availability_ws", agentnode.UICapUpstream, handleAvailabilityWS)
	agentnode.Register(http.MethodGet, "/api/upstream/sockets", agentnode.UICapUpstream, handleSocketList)
	agentnode.Register(http.MethodGet, "/api/upstream/health_check/status", agentnode.UICapUpstream, handleHealthCheckStatus)
	agentnode.Register(http.MethodPut, "/api/upstream/socket/:socket", agentnode.UICapUpstream, handleSocketUpdate)
}

// requireAgentNode returns the node the request was dispatched for. The node
// proxy only calls a registered handler after it loaded the node, so a missing
// node means the request did not go through the proxy.
func requireAgentNode(c *gin.Context) (*model.Node, bool) {
	node, ok := agentnode.NodeFromContext(c)
	if !ok {
		c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{
			"message": "this request is not served by an agent node",
		})
		return nil, false
	}
	return node, true
}

// writeUpstreamError relays an error to the browser. An answer from the agent
// keeps its status; a local validation error uses the cosy error shape the
// original handlers return.
func writeUpstreamError(c *gin.Context, err error) {
	var agentErr *agentnode.Error
	if errors.As(err, &agentErr) {
		agentnode.WriteError(c, err)
		return
	}
	cosy.ErrHandler(c, err)
}

// handleUpstreamList returns the managed groups and the upstream blocks defined
// elsewhere, both parsed on the controller from agent facts.
func handleUpstreamList(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	result, err := agentnode.ListUpstreams(c.Request.Context(), node)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data":     result.Data,
		"external": result.External,
		"dir":      result.Dir,
	})
}

// handleUpstreamGet returns one managed upstream with its references.
func handleUpstreamGet(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	detail, err := agentnode.GetUpstream(c.Request.Context(), node, c.Param("name"))
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// createUpstreamRequest lets a create call leave out `zone`: the outer field
// shadows Upstream.Zone when decoding, so its absence can be told apart from
// an explicit false.
type createUpstreamRequest struct {
	managed.Upstream
	Zone *bool `json:"zone"`
}

// handleUpstreamCreate adds a managed upstream group. New groups get a shared
// memory zone unless the request turns it off explicitly.
func handleUpstreamCreate(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	var req createUpstreamRequest
	if !cosy.BindAndValid(c, &req) {
		return
	}
	req.Upstream.Zone = req.Zone == nil || *req.Zone

	detail, err := agentnode.CreateUpstream(c.Request.Context(), node, &req.Upstream)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// handleUpstreamUpdate replaces the servers and settings of a managed
// upstream. The name in the path wins over the body, because renaming would
// orphan every site that references the group.
func handleUpstreamUpdate(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	var req managed.Upstream
	if !cosy.BindAndValid(c, &req) {
		return
	}
	req.Name = c.Param("name")

	detail, err := agentnode.UpdateUpstream(c.Request.Context(), node, &req)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// handleUpstreamDelete removes a managed upstream that no site or config
// references anymore.
func handleUpstreamDelete(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	if err := agentnode.DeleteUpstream(c.Request.Context(), node, c.Param("name")); err != nil {
		// A group still in use is a conflict with the configuration, not a
		// server failure; the frontend shows it as an actionable refusal.
		if agentnode.IsUpstreamInUse(err) {
			c.JSON(http.StatusConflict, err)
			return
		}
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

// handleUpstreamPreview validates an upstream and returns the configuration it
// would be saved as. It never touches the agent.
func handleUpstreamPreview(c *gin.Context) {
	if _, ok := requireAgentNode(c); !ok {
		return
	}
	var req managed.Upstream
	if !cosy.BindAndValid(c, &req) {
		return
	}
	content, fileName, err := agentnode.PreviewUpstream(&req)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"content":   content,
		"file_name": fileName,
	})
}

// handleServerState switches one server of an upstream block on or off. Only
// the `down` token is rewritten and the file is applied with a test and reload
// on the node.
func handleServerState(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	var req serverstate.Request
	if !cosy.BindAndValid(c, &req) {
		return
	}
	group, err := agentnode.SetServerState(c.Request.Context(), node, req)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, group)
}

// handleConvert moves an upstream block defined inside a site file into a
// managed upstream group. Both files are written in one apply transaction.
func handleConvert(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapFiles) {
		return
	}
	var req convert.Request
	if !cosy.BindAndValid(c, &req) {
		return
	}
	detail, err := agentnode.ConvertUpstream(c.Request.Context(), node, req)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}
