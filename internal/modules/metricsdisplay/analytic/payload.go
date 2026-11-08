package analytic

import (
	"context"
	"math"
	"sync"
	"time"

	psnet "github.com/shirou/gopsutil/v4/net"

	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/uozi-tech/cosy/logger"
)

// InitPayload returns the payload of GET /api/analytic/init for this core. It
// prefers the collector snapshot when the performance module is available,
// exactly like the removed handler, and falls back to the in-process history
// and sampling otherwise.
func InitPayload(ctx context.Context) InitResp {
	if snapshot, err := performance.LocalSnapshot(ctx); err == nil {
		return initPayloadFromSnapshot(snapshot)
	}
	return localInitPayload()
}

func localInitPayload() InitResp {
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

	return InitResp{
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
	}
}

// initPayloadFromSnapshot answers the bootstrap payload from a collector
// snapshot so a full node and a headless node report the same host.
func initPayloadFromSnapshot(snapshot *collectorapi.Snapshot) InitResp {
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
	return InitResp{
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
	}
}

var (
	statMu           sync.Mutex
	previousSnapshot *collectorapi.Snapshot
)

// StatPayload returns one /api/analytic frame. The removed streaming handler
// preferred the collector snapshot and remembered the previous one for disk IO
// deltas; when the performance module is unavailable it sampled the host
// directly. The same preference is kept here.
func StatPayload(ctx context.Context) (Stat, error) {
	if snapshot, err := performance.LocalSnapshot(ctx); err == nil {
		statMu.Lock()
		stat := statFromSnapshot(snapshot, previousSnapshot)
		previousSnapshot = snapshot
		statMu.Unlock()
		return stat, nil
	}
	return localStatPayload()
}

func localStatPayload() (Stat, error) {
	stat := Stat{}

	memory, err := analytic.GetMemoryStat()
	if err != nil {
		return Stat{}, err
	}
	stat.Memory = memory

	cpuUserUsage, cpuTotalUsage, err := analytic.GetCPUUsage()
	if err != nil {
		return Stat{}, err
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
		return Stat{}, err
	}

	stat.LoadAvg, err = load.Avg()
	if err != nil {
		return Stat{}, err
	}

	stat.Disk, err = analytic.GetDiskStat()
	if err != nil {
		return Stat{}, err
	}

	network, err := analytic.GetNetworkStat()
	if err != nil {
		return Stat{}, err
	}
	stat.Network = *network
	stat.SampledAt = time.Now().UnixMilli()
	return stat, nil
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
