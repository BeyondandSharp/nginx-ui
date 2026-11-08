// Package analytic builds the analytics payloads the metrics-display artifact
// forwards. The collector state, the analytics history and the node map stay in
// the core; the artifact reads the rendered payloads through the read-only
// metrics store. The /api/node handler also stays here because a full-node peer
// calls it directly and a runtime agent is answered from its versioned API.
// A runtime (minimal-agent) node cannot host the artifact, so runtime.go keeps
// the controller-served analytics fallback for it; a full core always uses the
// artifact.
package analytic

import (
	"fmt"
	"net/http"
	"runtime"

	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/uozi-tech/cosy/logger"
)

// GetNode answers GET /api/node. It is core-owned: the node card is exchanged
// between full-node peers, while a runtime agent is answered from its versioned
// API. Only the dashboard analytics surface moved into the artifact.
func GetNode(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		serveRuntimeNodeInfo(c)
		return
	}
	if snapshot, err := performance.LocalSnapshot(c.Request.Context()); err == nil {
		serveNodeInfoFromSnapshot(c, snapshot)
		return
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
