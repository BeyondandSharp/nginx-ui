package analytic

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	psnet "github.com/shirou/gopsutil/v4/net"
	"github.com/uozi-tech/cosy/logger"
)

const (
	// runtimeStatInterval mirrors the one-second cadence of the removed
	// /api/analytic stream.
	runtimeStatInterval = time.Second
	// runtimeNodeInterval mirrors the ten-second cadence of the removed
	// /api/analytic/intro and /api/analytic/nodes streams.
	runtimeNodeInterval = 10 * time.Second
	// runtimeIntroFullInfoTicks is the number of intro ticks before the
	// complete node card is sent again, matching the removed handler.
	runtimeIntroFullInfoTicks = 6
)

// GetAnalyticInit serves GET /api/analytic/init for a runtime node. It
// prefers the collector module on the agent and falls back to the basic host
// facts from the agent info and status endpoints, exactly like the removed
// handler.
func GetAnalyticInit(c *gin.Context) {
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if snapshot, collectErr := agentmodules.Collect(c.Request.Context(), client); collectErr == nil {
		c.JSON(http.StatusOK, initPayloadFromSnapshot(snapshot))
		return
	}
	serveRuntimeAnalyticInitBasic(c, client)
}

// serveRuntimeAnalyticInitBasic answers the bootstrap payload from the agent
// info and status endpoints when the collector module is unavailable.
func serveRuntimeAnalyticInitBasic(c *gin.Context, client *agentclient.Client) {
	info, err := client.Info(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	status, err := client.Status(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	cpuInfo := make([]cpu.InfoStat, 0, status.System.CPUNum)
	for index := 0; index < status.System.CPUNum; index++ {
		cpuInfo = append(cpuInfo, cpu.InfoStat{CPU: int32(index)})
	}
	c.JSON(http.StatusOK, InitResp{
		Host: &host.InfoStat{OS: info.GOOS, Platform: info.GOOS, KernelArch: info.GOARCH},
		CPU:  CPURecords{Info: cpuInfo},
		Memory: analytic.MemStat{
			Total:    status.System.MemoryTotal,
			Pressure: status.System.MemoryPercent,
		},
		Disk: analytic.DiskStat{
			Total: status.System.DiskTotal, Percentage: status.System.DiskPercent,
		},
		LoadAvg: &load.AvgStat{
			Load1: status.System.Load1, Load5: status.System.Load5, Load15: status.System.Load15,
		},
	})
}

// Analytic serves the /api/analytic WebSocket for a runtime node. It
// streams one stat frame per tick, preferring the collector module on the
// agent and falling back to the agent status endpoint, exactly like the
// removed handler.
func Analytic(c *gin.Context) {
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ws, ok := upgradeRuntimeWebSocket(c)
	if !ok {
		return
	}
	defer ws.Close()
	serveRuntimeSnapshotAnalytic(c, ws, client)
}

func serveRuntimeSnapshotAnalytic(c *gin.Context, ws *websocket.Conn, client *agentclient.Client) {
	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()
	peerGone := keepalive.Done()

	var previous *collectorapi.Snapshot
	for {
		snapshot, collectErr := agentmodules.Collect(c.Request.Context(), client)
		var stat Stat
		if collectErr == nil {
			stat = statFromSnapshot(snapshot, previous)
			previous = snapshot
		} else {
			status, statusErr := client.Status(c.Request.Context())
			if statusErr != nil {
				logger.Error(statusErr)
				if !waitRuntimeTick(c.Request.Context(), peerGone, runtimeStatInterval) {
					return
				}
				continue
			}
			stat = statFromStatus(status)
		}
		_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
		if err := ws.WriteJSON(stat); err != nil {
			if helper.IsUnexpectedWebsocketError(err) {
				logger.Error(err)
			}
			return
		}
		if !waitRuntimeTick(c.Request.Context(), peerGone, runtimeStatInterval) {
			return
		}
	}
}

// statFromStatus builds a stat frame from the agent status endpoint when the
// collector module is unavailable.
func statFromStatus(status *agentapi.Status) Stat {
	now := time.Now()
	total := math.Min(100, math.Max(0, status.System.CPUPercent))
	return Stat{
		SampledAt: now.UnixMilli(),
		Uptime:    status.System.Uptime,
		LoadAvg: &load.AvgStat{
			Load1: status.System.Load1, Load5: status.System.Load5, Load15: status.System.Load15,
		},
		CPU: CPUStat{Idle: 100 - total, Total: total},
		Memory: analytic.MemStat{
			Total: status.System.MemoryTotal,
			Used:  fmt.Sprintf("%.2f%%", status.System.MemoryPercent),
		},
		Disk:    analytic.DiskStat{Total: status.System.DiskTotal, Percentage: status.System.DiskPercent},
		Network: psnet.IOCountersStat{},
	}
}

// GetNodeStat restores the removed /api/analytic/intro handler as the runtime
// dispatch fallback. It is unreachable for a runtime node today: the runtime
// WebSocket policy keeps the pre-migration 409 because the removed handler had
// no per-node branch and streamed the controller's own node card, which would
// misrepresent the selected node. It stays wired so the route has an explicit
// controller fallback while a full core keeps dispatching to the artifact.
func GetNodeStat(c *gin.Context) {
	ws, ok := upgradeRuntimeWebSocket(c)
	if !ok {
		return
	}
	defer ws.Close()

	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()
	peerGone := keepalive.Done()

	counter := 0
	for {
		frame := NodeIntroPayload(counter%runtimeIntroFullInfoTicks == 0)
		_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
		if err := ws.WriteJSON(frame); err != nil {
			if helper.IsUnexpectedWebsocketError(err) {
				logger.Error(err)
			}
			return
		}
		counter++
		if !waitRuntimeTick(c.Request.Context(), peerGone, runtimeNodeInterval) {
			return
		}
	}
}

// GetNodesAnalytic serves the /api/analytic/nodes WebSocket for a runtime
// node. It streams the controller's node map snapshot on the removed handler's
// cadence.
func GetNodesAnalytic(c *gin.Context) {
	ws, ok := upgradeRuntimeWebSocket(c)
	if !ok {
		return
	}
	defer ws.Close()

	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()
	peerGone := keepalive.Done()

	for {
		_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
		if err := ws.WriteJSON(NodesSnapshotPayload()); err != nil {
			if helper.IsUnexpectedWebsocketError(err) {
				logger.Error(err)
			}
			return
		}
		if !waitRuntimeTick(c.Request.Context(), peerGone, runtimeNodeInterval) {
			return
		}
	}
}

func upgradeRuntimeWebSocket(c *gin.Context) (*websocket.Conn, bool) {
	upGrader := websocket.Upgrader{
		CheckOrigin: middleware.CheckWebSocketOrigin,
	}
	ws, err := upGrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return nil, false
	}
	return ws, true
}

func waitRuntimeTick(ctx context.Context, peerGone <-chan struct{}, interval time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-peerGone:
		return false
	case <-time.After(interval):
		return true
	}
}
