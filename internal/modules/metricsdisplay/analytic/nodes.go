package analytic

import (
	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/uozi-tech/cosy/logger"
)

// NodeStatPayload returns one /api/analytic/intro stat-only frame. The payload
// is the same shape the removed streaming handler sent between full updates.
func NodeStatPayload() analytic.NodeStat {
	return analytic.GetNodeStat()
}

// NodeIntroPayload returns the /api/analytic/intro frame the streaming handler
// sent every sixth tick: the complete node information together with the stat.
// When the runtime information is unavailable it falls back to a stat-only
// frame, exactly like the removed handler.
func NodeIntroPayload(full bool) any {
	if !full {
		return analytic.GetNodeStat()
	}

	runtimeInfo, err := version.GetRuntimeInfo()
	if err != nil {
		logger.Error("Failed to get runtime info:", err)
		return analytic.GetNodeStat()
	}
	cpuInfo, _ := cpu.Info()
	memory, _ := analytic.GetMemoryStat()
	ver := version.GetVersionInfo()
	diskUsage, _ := analytic.GetDiskStat()

	return analytic.Node{
		NodeInfo: analytic.NodeInfo{
			NodeRuntimeInfo: runtimeInfo,
			CPUNum:          len(cpuInfo),
			MemoryTotal:     memory.Total,
			DiskTotal:       diskUsage.Total,
			Version:         ver.Version,
		},
		NodeStat: analytic.GetNodeStat(),
	}
}

// NodesSnapshotPayload returns the /api/analytic/nodes frame: a consistent copy
// of the node map the core keeps for every known node.
func NodesSnapshotPayload() analytic.TNodeMap {
	return analytic.SnapshotNodeMap()
}
