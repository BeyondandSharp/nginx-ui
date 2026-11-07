package analytic

import (
	"context"
	"fmt"
	psnet "github.com/shirou/gopsutil/v4/net"
	"math"
	"net/http"
	"runtime"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/kernel"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/uozi-tech/cosy/logger"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func Analytic(c *gin.Context) {
	serveAnalytic(c, analytic.GetCPUUsage)
}

// snapshotSourceFor returns the collector source for the selected node. A local
// core reads its own module, a remote node asks that node; the client is only
// set for a remote node, which can fall back to its core status endpoint.
func snapshotSourceFor(c *gin.Context) (func(context.Context) (*collectorapi.Snapshot, error), *agentclient.Client) {
	if !nodecontext.IsRuntime(c) {
		return performance.LocalSnapshot, nil
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		logger.Error(err)
		return nil, nil
	}
	return func(ctx context.Context) (*collectorapi.Snapshot, error) {
		return agentmodules.Collect(ctx, client)
	}, client
}

func serveAnalytic(c *gin.Context, sampleCPU func() (float64, float64, error)) {
	var upGrader = websocket.Upgrader{
		CheckOrigin: middleware.CheckWebSocketOrigin,
	}
	// upgrade http to websocket
	ws, err := upGrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}

	defer ws.Close()

	source, client := snapshotSourceFor(c)
	if source != nil {
		if client != nil {
			serveSnapshotAnalytic(c, ws, source, client)
			return
		}
		// A local core uses the collector worker when its artifact exists.
		if _, err := source(c.Request.Context()); err == nil {
			serveSnapshotAnalytic(c, ws, source, nil)
			return
		}
	}

	// This handler only writes. The keepalive owns the reader so pongs are
	// processed, and Done fires when the peer stops answering pings.
	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()
	peerGone := keepalive.Done()

	var stat Stat

	// waitNext throttles the loop and reports whether it should keep running.
	//
	// Every error path has to go through it. A bare `continue` would spin this
	// goroutine at full speed while flooding the log, and - because the
	// cancellation check lives at the bottom of the loop - it would also never
	// notice that the peer disconnected or that the process is shutting down,
	// leaking one hot goroutine per dashboard connection.
	waitNext := func() bool {
		select {
		case <-kernel.Context.Done():
			logger.Debug("Analytic: Context cancelled, closing WebSocket")
			return false
		case <-peerGone:
			logger.Debug("Analytic: peer disconnected, closing WebSocket")
			return false
		case <-time.After(1 * time.Second):
			return true
		}
	}

	for {
		stat.Memory, err = analytic.GetMemoryStat()
		if err != nil {
			logger.Error(err)
			if !waitNext() {
				return
			}
			continue
		}

		cpuUserUsage, cpuTotalUsage, err := sampleCPU()
		if err != nil {
			logger.Error(err)
			if !waitNext() {
				return
			}
			continue
		}

		cpuUserUsage = math.Round(cpuUserUsage*100) / 100
		cpuTotalUsage = math.Round(cpuTotalUsage*100) / 100
		stat.CPU = CPUStat{
			User: cpuUserUsage,
			// Clients derive total usage from User + System, so include all
			// remaining busy modes here (nice, IRQ and steal as well as system).
			System: math.Round((cpuTotalUsage-cpuUserUsage)*100) / 100,
			Idle:   math.Round((100-cpuTotalUsage)*100) / 100,
			Total:  cpuTotalUsage,
		}

		stat.Uptime, err = analytic.Uptime()
		if err != nil {
			logger.Error(err)
			if !waitNext() {
				return
			}
			continue
		}

		stat.LoadAvg, err = load.Avg()
		if err != nil {
			logger.Error(err)
			if !waitNext() {
				return
			}
			continue
		}

		stat.Disk, err = analytic.GetDiskStat()
		if err != nil {
			logger.Error(err)
			if !waitNext() {
				return
			}
			continue
		}

		network, err := analytic.GetNetworkStat()
		if err != nil {
			logger.Error(err)
			if !waitNext() {
				return
			}
			continue
		}

		stat.Network = *network
		stat.SampledAt = time.Now().UnixMilli()

		// write
		_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
		err = ws.WriteJSON(stat)
		if err != nil {
			if helper.IsUnexpectedWebsocketError(err) {
				logger.Error(err)
			}
			break
		}

		if !waitNext() {
			return
		}
	}
}

func GetAnalyticInit(c *gin.Context) {
	source, client := snapshotSourceFor(c)
	if source != nil {
		if snapshot, err := source(c.Request.Context()); err == nil {
			serveAnalyticInitFromSnapshot(c, snapshot)
			return
		} else if client != nil {
			serveRuntimeAnalyticInitBasic(c, client)
			return
		}
	}
	cpuInfo, err := cpu.Info()
	if err != nil {
		logger.Error(err)
	}

	network, err := analytic.GetNetworkStat()
	if err != nil {
		logger.Error(err)
	}

	memory, err := analytic.GetMemoryStat()
	if err != nil {
		logger.Error(err)
	}

	diskStat, err := analytic.GetDiskStat()
	if err != nil {
		logger.Error(err)
	}

	hostInfo, err := host.Info()
	if err != nil {
		logger.Error(err)
		hostInfo = &host.InfoStat{}
	}
	if uptime, err := analytic.Uptime(); err == nil {
		hostInfo.Uptime = uptime
	}

	switch hostInfo.Platform {
	case "ubuntu":
		hostInfo.Platform = "Ubuntu"
	case "centos":
		hostInfo.Platform = "CentOS"
	}

	loadAvg, err := load.Avg()
	if err != nil {
		logger.Error(err)
		loadAvg = &load.AvgStat{}
	}

	ipAddresses, err := analytic.GetHostIPAddresses()
	if err != nil {
		logger.Error(err)
	}

	c.JSON(http.StatusOK, InitResp{
		Host:        hostInfo,
		IPAddresses: ipAddresses,
		CPU: CPURecords{
			Info:  cpuInfo,
			User:  analytic.CpuUserRecord,
			Total: analytic.CpuTotalRecord,
		},
		Network: NetworkRecords{
			Init:      *network,
			BytesRecv: analytic.NetRecvRecord,
			BytesSent: analytic.NetSentRecord,
		},
		DiskIO: DiskIORecords{
			Writes: analytic.DiskWriteRecord,
			Reads:  analytic.DiskReadRecord,
		},
		Memory:  memory,
		Disk:    diskStat,
		LoadAvg: loadAvg,
	})
}

func GetNode(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		serveRuntimeNodeInfo(c)
		return
	}
	source, _ := snapshotSourceFor(c)
	if source != nil {
		if snapshot, err := source(c.Request.Context()); err == nil {
			serveNodeInfoFromSnapshot(c, snapshot)
			return
		}
	}
	cpuInfo, err := cpu.Info()
	if err != nil {
		logger.Error(err)
	}

	memory, err := analytic.GetMemoryStat()
	if err != nil {
		logger.Error(err)
	}

	diskStat, err := analytic.GetDiskStat()
	if err != nil {
		logger.Error(err)
	}

	hostInfo, err := host.Info()
	if err != nil {
		logger.Error(err)
		hostInfo = &host.InfoStat{}
	}
	if uptime, err := analytic.Uptime(); err == nil {
		hostInfo.Uptime = uptime
	}

	switch hostInfo.Platform {
	case "ubuntu":
		hostInfo.Platform = "Ubuntu"
	case "centos":
		hostInfo.Platform = "CentOS"
	}

	runtimeInfo, err := version.GetRuntimeInfo()
	if err != nil {
		logger.Error("Failed to get runtime info:", err)
		runtimeInfo = version.RuntimeInfo{
			OS:   fmt.Sprintf("%s %s", hostInfo.Platform, hostInfo.PlatformVersion),
			Arch: runtime.GOARCH,
		}
	}

	ver := version.GetVersionInfo()

	nodeInfo := analytic.NodeInfo{
		NodeRuntimeInfo: runtimeInfo,
		Version:         ver.Version,
		CPUNum:          len(cpuInfo),
		MemoryTotal:     memory.Total,
		DiskTotal:       diskStat.Total,
	}

	c.JSON(http.StatusOK, nodeInfo)
}

// serveNodeInfoFromSnapshot answers the node card from a collector snapshot so
// a full node and a headless node report the same counters.
func serveNodeInfoFromSnapshot(c *gin.Context, snapshot *collectorapi.Snapshot) {
	server := snapshot.Server
	runtimeInfo, err := version.GetRuntimeInfo()
	if err != nil {
		runtimeInfo = version.RuntimeInfo{OS: server.OS, Arch: server.KernelArch}
	}
	ver := version.GetVersionInfo()
	c.JSON(http.StatusOK, analytic.NodeInfo{
		NodeRuntimeInfo: runtimeInfo,
		Version:         ver.Version,
		CPUNum:          server.CPUNum,
		MemoryTotal:     server.MemoryTotal,
		DiskTotal:       server.DiskTotal,
	})
}

func serveRuntimeNodeInfo(c *gin.Context) {
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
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
	c.JSON(http.StatusOK, analytic.NodeInfo{
		NodeRuntimeInfo: version.RuntimeInfo{
			OS:         info.GOOS,
			Arch:       info.GOARCH,
			ExPath:     info.Nginx.SbinPath,
			CurVersion: &version.Info{Version: info.AgentVersion},
		},
		Version:        info.AgentVersion,
		CPUNum:         status.System.CPUNum,
		MemoryTotal:    status.System.MemoryTotal,
		DiskTotal:      status.System.DiskTotal,
		Kind:           model.NodeKindRuntime,
		AgentVersion:   info.AgentVersion,
		RuntimeVersion: info.RuntimeVersion,
		Capabilities:   info.Capabilities,
	})
}

func serveAnalyticInitFromSnapshot(c *gin.Context, snapshot *collectorapi.Snapshot) {
	server := snapshot.Server
	cpuInfo := make([]cpu.InfoStat, 0, server.CPUNum)
	for index := 0; index < server.CPUNum; index++ {
		cpuInfo = append(cpuInfo, cpu.InfoStat{
			CPU: int32(index), ModelName: server.CPUModel, Mhz: server.CPUMHz,
			Cores: int32(server.CPUCores),
		})
	}
	now := snapshot.CollectedAt
	if now.IsZero() {
		now = time.Now()
	}
	c.JSON(http.StatusOK, InitResp{
		Host: &host.InfoStat{
			Hostname: server.Hostname, OS: server.OS, Platform: server.Platform,
			PlatformFamily: server.PlatformFamily, PlatformVersion: server.PlatformVersion,
			KernelVersion: server.KernelVersion, KernelArch: server.KernelArch,
			VirtualizationSystem: server.VirtualizationSystem,
			VirtualizationRole:   server.VirtualizationRole, Uptime: server.Uptime,
		},
		IPAddresses: server.IPAddresses,
		CPU: CPURecords{
			Info:  cpuInfo,
			User:  []analytic.Usage[float64]{{Time: now, Usage: server.CPUUserPercent}},
			Total: []analytic.Usage[float64]{{Time: now, Usage: server.CPUPercent}},
		},
		Network: NetworkRecords{
			Init: psnet.IOCountersStat{
				Name: "agent", BytesRecv: server.NetworkRecvBytes, BytesSent: server.NetworkSentBytes,
			},
			BytesRecv: []analytic.Usage[uint64]{{Time: now, Usage: server.NetworkRecvBytes}},
			BytesSent: []analytic.Usage[uint64]{{Time: now, Usage: server.NetworkSentBytes}},
		},
		DiskIO: DiskIORecords{
			Writes: []analytic.Usage[uint64]{{Time: now}},
			Reads:  []analytic.Usage[uint64]{{Time: now}},
		},
		Memory: analytic.MemStat{
			Total: server.MemoryTotal, Used: server.MemoryUsed, Cached: server.MemoryCached,
			Free: server.MemoryFree, SwapTotal: server.SwapTotal, SwapUsed: server.SwapUsed,
			SwapCached: server.SwapCached, SwapPercent: server.SwapPercent,
			Pressure: server.MemoryPercent,
		},
		Disk: analytic.DiskStat{
			Total: server.DiskTotal, Used: server.DiskUsed, Percentage: server.DiskPercent,
		},
		LoadAvg: &load.AvgStat{
			Load1: server.Load1, Load5: server.Load5, Load15: server.Load15,
		},
	})
}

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

func serveSnapshotAnalytic(c *gin.Context, ws *websocket.Conn, source func(context.Context) (*collectorapi.Snapshot, error), client *agentclient.Client) {
	var previous *collectorapi.Snapshot
	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()
	peerGone := keepalive.Done()

	for {
		snapshot, collectErr := source(c.Request.Context())
		var stat Stat
		if collectErr == nil {
			stat = statFromSnapshot(snapshot, previous)
			previous = snapshot
		} else if client != nil {
			status, statusErr := client.Status(c.Request.Context())
			if statusErr != nil {
				logger.Error(statusErr)
				if !waitAnalyticTick(peerGone) {
					return
				}
				continue
			}
			stat = statFromStatus(status)
		} else {
			logger.Debugf("analytic collector is unavailable: %v", collectErr)
			if !waitAnalyticTick(peerGone) {
				return
			}
			continue
		}
		_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
		if err := ws.WriteJSON(stat); err != nil {
			if helper.IsUnexpectedWebsocketError(err) {
				logger.Error(err)
			}
			return
		}
		if !waitAnalyticTick(peerGone) {
			return
		}
	}
}

func statFromSnapshot(snapshot, previous *collectorapi.Snapshot) Stat {
	server := snapshot.Server
	now := snapshot.CollectedAt
	if now.IsZero() {
		now = time.Now()
	}
	var writes, reads uint64
	if previous != nil {
		if server.DiskWriteOps >= previous.Server.DiskWriteOps {
			writes = server.DiskWriteOps - previous.Server.DiskWriteOps
		}
		if server.DiskReadOps >= previous.Server.DiskReadOps {
			reads = server.DiskReadOps - previous.Server.DiskReadOps
		}
	}
	return Stat{
		SampledAt: now.UnixMilli(),
		Uptime:    server.Uptime,
		LoadAvg: &load.AvgStat{
			Load1: server.Load1, Load5: server.Load5, Load15: server.Load15,
		},
		CPU: CPUStat{
			User: server.CPUUserPercent, System: server.CPUSystemPercent,
			Idle: server.CPUIdlePercent, Total: server.CPUPercent,
		},
		Memory: analytic.MemStat{
			Total: server.MemoryTotal, Used: server.MemoryUsed, Cached: server.MemoryCached,
			Free: server.MemoryFree, SwapTotal: server.SwapTotal, SwapUsed: server.SwapUsed,
			SwapCached: server.SwapCached, SwapPercent: server.SwapPercent,
			Pressure: server.MemoryPercent,
		},
		Disk: analytic.DiskStat{
			Total: server.DiskTotal, Used: server.DiskUsed, Percentage: server.DiskPercent,
			Writes: analytic.Usage[uint64]{Time: now, Usage: writes},
			Reads:  analytic.Usage[uint64]{Time: now, Usage: reads},
		},
		Network: psnet.IOCountersStat{
			Name: "agent", BytesRecv: server.NetworkRecvBytes, BytesSent: server.NetworkSentBytes,
		},
	}
}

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

func waitAnalyticTick(peerGone <-chan struct{}) bool {
	select {
	case <-kernel.Context.Done():
		return false
	case <-peerGone:
		return false
	case <-time.After(time.Second):
		return true
	}
}
