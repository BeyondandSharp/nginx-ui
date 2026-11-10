package nginx

import (
	"context"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/kernel"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	wsutil "github.com/0xJacky/Nginx-UI/internal/websocket"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy/logger"
)

// dashboardSampler keeps the previous collector snapshot per node so CPU
// deltas are computed in the core rather than in the module.
var dashboardSampler = performance.NewRuntimeSampler()

// runtimeUnsupported rejects routes that need the local nginx installation.
// The middleware form keeps the route table declarative and lets the handler
// stay unchanged for a full node.
func runtimeUnsupported(c *gin.Context) {
	if !nodecontext.IsRuntime(c) {
		c.Next()
		return
	}
	c.AbortWithStatusJSON(http.StatusConflict, gin.H{
		"code":    agentapi.CodeUnsupported,
		"message": "this feature is not available on a runtime node",
	})
}

// dashboardSnapshot returns one collector snapshot for the selected node.
func dashboardSnapshot(ctx context.Context, node *model.Node, client *agentclient.Client) (*collectorapi.Snapshot, error) {
	if !nodemodule.IsRemote(node) {
		return performance.LocalSnapshot(ctx)
	}
	if err := nodemodule.Ensure(ctx, node, client, collectorapi.ModuleName); err != nil {
		return nil, err
	}
	return agentmodules.Collect(ctx, client)
}

// dashboardResponse builds the detail-status payload for the selected node.
// A local core without the collector artifact keeps the in-process collector.
func dashboardResponse(c *gin.Context) (performance.NginxPerformanceResponse, bool) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return performance.NginxPerformanceResponse{}, false
	}
	ctx := c.Request.Context()
	snapshot, err := dashboardSnapshot(ctx, node, client)
	if err != nil {
		if nodemodule.IsRemote(node) {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return performance.NginxPerformanceResponse{}, false
		}
		return performance.GetPerformanceDataContext(ctx), true
	}
	key := uint64(0)
	if node != nil {
		key = node.ID
	}
	return dashboardSampler.Build(key, snapshot), true
}

// runtimeToggleStubStatus cannot edit a remote configuration yet. Returning an
// explicit capability error keeps the UI honest instead of silently editing
// the core's own files.
func runtimeToggleStubStatus(c *gin.Context) {
	c.JSON(http.StatusConflict, gin.H{
		"code":    agentapi.CodeUnsupported,
		"message": "toggling stub_status is not available on a runtime node",
	})
}

func performanceModuleStatus(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	state, ok := nodemodule.Status(c.Request.Context(), node, client, collectorapi.ModuleName)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"message": "performance module is not installed"})
		return
	}
	c.JSON(http.StatusOK, state)
}

func enablePerformanceModule(c *gin.Context) {
	setPerformanceModule(c, true)
}

func disablePerformanceModule(c *gin.Context) {
	setPerformanceModule(c, false)
}

func setPerformanceModule(c *gin.Context, enabled bool) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if err := nodemodule.SetEnabled(c.Request.Context(), node, client, collectorapi.ModuleName, enabled); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	state, ok := nodemodule.Status(c.Request.Context(), node, client, collectorapi.ModuleName)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"message": "performance module is not installed"})
		return
	}
	c.JSON(http.StatusOK, state)
}

// serveRuntimeDetailStatusWS streams collector snapshots to the dashboard.
// Every tick installs the collector on first use, then reuses the sampler so
// the response shape matches the local dashboard exactly.
func serveRuntimeDetailStatusWS(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ws, err := wsutil.Upgrade(c)
	if err != nil {
		logger.Error("Failed to upgrade connection:", err)
		return
	}
	defer ws.Close()

	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()

	send := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		snapshot, err := dashboardSnapshot(ctx, node, client)
		if err != nil {
			logger.Warn("Runtime collector is unavailable:", err)
			return false
		}
		key := uint64(0)
		if node != nil {
			key = node.ID
		}
		return ws.WriteJSON(dashboardSampler.Build(key, snapshot)) == nil
	}

	if !send() {
		return
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-keepalive.Done():
			return
		case <-kernel.Context.Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}
