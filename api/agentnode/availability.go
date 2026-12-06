package agentnode

import (
	"net/http"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/kernel"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// handleAvailability returns the upstream availability of the selected agent
// node. The node probes its own backends because loopback and Unix socket
// targets only exist there; the controller only assembles the answer.
func handleAvailability(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapProbe) {
		return
	}
	snapshot, err := agentnode.AvailabilityFor(c.Request.Context(), node)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"results":          snapshot.Results,
		"targets":          snapshot.Targets,
		"last_update_time": snapshot.LastUpdateTime,
		"target_count":     snapshot.TargetCount,
	})
}

// handleAvailabilityWS pushes the availability of the selected agent node
// while a page is subscribed. The frame is the same map the original
// node-side WebSocket sent, so the frontend needs no change.
func handleAvailabilityWS(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapProbe) {
		return
	}

	upGrader := websocket.Upgrader{
		CheckOrigin: middleware.CheckWebSocketOrigin,
	}
	ws, err := upGrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}
	defer ws.Close()

	// This handler only pushes. The keepalive owns the reader, so a peer that
	// vanished without a close frame ends the session within the pong wait.
	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()

	ctx := c.Request.Context()
	push := func() bool {
		snapshot, err := agentnode.AvailabilityFor(ctx, node)
		if err != nil {
			// The connection stays open: a node that went away for one tick
			// is retried, and the page gets an empty snapshot instead of
			// keeping a stale one.
			logger.Error(err)
			return writeAvailability(ws, map[string]*upstream.Status{})
		}
		return writeAvailability(ws, snapshot.Results)
	}

	// Send the first snapshot immediately, so a page does not wait a tick.
	if !push() {
		return
	}

	// kernel.Context is nil until the process boots, and a nil channel blocks
	// forever in the select below.
	var kernelDone <-chan struct{}
	if kernel.Context != nil {
		kernelDone = kernel.Context.Done()
	}

	ticker := time.NewTicker(agentnode.AvailabilityPushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-keepalive.Done():
			logger.Debug("AvailabilityWebSocket: peer disconnected, closing WebSocket")
			return

		case <-ticker.C:
			if !push() {
				return
			}

		case <-kernelDone:
			logger.Debug("AvailabilityWebSocket: context cancelled, closing WebSocket")
			return
		}
	}
}

// writeAvailability pushes one availability snapshot and reports whether the
// handler should keep pushing. A failed or timed-out write leaves the
// connection unusable, so every error ends the session.
func writeAvailability(ws *websocket.Conn, results map[string]*upstream.Status) bool {
	_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
	if err := ws.WriteJSON(results); err != nil {
		if helper.IsUnexpectedWebsocketError(err) {
			logger.Error("Failed to send WebSocket update:", err)
		}
		return false
	}
	return true
}

// handleSocketList returns every upstream socket of the selected agent node
// with its enabled switch and the last probe result.
func handleSocketList(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapProbe) {
		return
	}
	list, globalHealthCheckEnabled, err := agentnode.SocketListFor(c.Request.Context(), node)
	if err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data":                        list,
		"global_health_check_enabled": globalHealthCheckEnabled,
	})
}

// handleHealthCheckStatus returns the controller-wide health check setting in
// the shape the original handler used. An agent has no node-side setting to
// read, so every agent node shows the controller's global switch.
func handleHealthCheckStatus(c *gin.Context) {
	if _, ok := requireAgentNode(c); !ok {
		return
	}
	enabled, intervalSeconds := agentnode.UpstreamHealthCheck()
	c.JSON(http.StatusOK, gin.H{
		"enabled":          enabled,
		"interval_seconds": intervalSeconds,
	})
}

// handleSocketUpdate stores whether the availability checker probes one socket
// of the selected agent node. The next probe skips a disabled socket; the node
// database is never touched.
func handleSocketUpdate(c *gin.Context) {
	node, ok := requireAgentNode(c)
	if !ok {
		return
	}
	if !EnsureCapability(c, agentproto.CapProbe) {
		return
	}
	socket := strings.TrimSpace(c.Param("socket"))
	if socket == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "a socket is required"})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if !cosy.BindAndValid(c, &req) {
		return
	}
	if err := agentnode.SetSocketEnabled(c.Request.Context(), node.ID, socket, req.Enabled); err != nil {
		writeUpstreamError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Socket config updated successfully"})
}
