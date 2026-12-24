//go:build windows

package main

import (
	"os"
	"runtime"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	gopsutilnet "github.com/shirou/gopsutil/v4/net"
)

// --- Windows metric readers ----------------------------------------------

func readAnalyticCPUTimes() (analyticCPUTimes, bool) {
	stats, err := cpu.Times(false)
	if err != nil || len(stats) == 0 {
		return analyticCPUTimes{}, false
	}
	stat := stats[0]
	return analyticCPUTimes{
		user:      stat.User,
		nice:      stat.Nice,
		system:    stat.System,
		idle:      stat.Idle,
		iowait:    stat.Iowait,
		irq:       stat.Irq,
		softirq:   stat.Softirq,
		steal:     stat.Steal,
		guest:     stat.Guest,
		guestNice: stat.GuestNice,
	}, true
}

func readAnalyticNetwork() analyticIOStat {
	stat := analyticIOStat{Name: "analytic.network"}
	counters, err := gopsutilnet.IOCounters(true)
	if err != nil {
		return stat
	}
	counted := countedAnalyticInterfaces()
	for _, counter := range counters {
		if !counted[counter.Name] {
			continue
		}
		stat.BytesRecv += counter.BytesRecv
		stat.PacketsRecv += counter.PacketsRecv
		stat.BytesSent += counter.BytesSent
		stat.PacketsSent += counter.PacketsSent
		// Windows has no fifo counters; error and drop counters keep their zero
		// values per the agent dashboard contract.
	}
	return stat
}

func readDiskIOCounters() (reads, writes uint64) {
	counters, err := disk.IOCounters()
	if err != nil {
		return 0, 0
	}
	for _, counter := range counters {
		reads += counter.ReadCount
		writes += counter.WriteCount
	}
	return reads, writes
}

func readAnalyticMemoryStat() analyticMemStat {
	memory, err := mem.VirtualMemory()
	if err != nil || memory == nil {
		return analyticMemStat{}
	}
	total := memory.Total
	used := memory.Used
	pressure := 0.0
	if total > 0 {
		pressure = round2(float64(used) / float64(total) * 100)
	}
	swapTotal, swapUsed := readSwapMemory()
	swapFree := uint64(0)
	if swapTotal > swapUsed {
		swapFree = swapTotal - swapUsed
	}
	swapPercent := round2(100 * float64(swapTotal-swapFree) / max(float64(swapTotal), 1))
	return analyticMemStat{
		Total:       humanizeIBytes(total),
		Used:        humanizeIBytes(used),
		Cached:      humanizeIBytes(memory.Cached),
		Free:        humanizeIBytes(memory.Free),
		SwapUsed:    humanizeIBytes(swapUsed),
		SwapTotal:   humanizeIBytes(swapTotal),
		SwapCached:  humanizeIBytes(0),
		SwapPercent: swapPercent,
		Pressure:    pressure,
	}
}

func readAnalyticDiskUsage() analyticDiskStat {
	stat := analyticDiskStat{Partitions: []analyticPartitionStat{}}
	partitions, err := disk.Partitions(false)
	if err != nil {
		return stat
	}
	if len(partitions) == 0 {
		partitions, err = disk.Partitions(true)
		if err != nil {
			return stat
		}
	}
	var totalSize, totalUsed uint64
	seen := make(map[uint64]struct{})
	for _, partition := range partitions {
		usage, err := disk.Usage(partition.Mountpoint)
		if err != nil || usage == nil {
			continue
		}
		total := usage.Total
		free := usage.Free
		used := uint64(0)
		if total > free {
			used = total - free
		}
		percentage := 0.0
		if total > 0 {
			percentage = round2(float64(used) / float64(total) * 100)
		}
		stat.Partitions = append(stat.Partitions, analyticPartitionStat{
			Mountpoint: partition.Mountpoint,
			Device:     partition.Device,
			Fstype:     partition.Fstype,
			Total:      humanizeIBytes(total),
			Used:       humanizeIBytes(used),
			Free:       humanizeIBytes(free),
			Percentage: percentage,
		})
		if dev, ok := deviceID(partition.Mountpoint); ok {
			if _, dup := seen[dev]; dup {
				continue
			}
			seen[dev] = struct{}{}
		}
		totalSize += total
		totalUsed += used
	}
	overall := 0.0
	if totalSize > 0 {
		overall = round2(float64(totalUsed) / float64(totalSize) * 100)
	}
	stat.Total = humanizeIBytes(totalSize)
	stat.Used = humanizeIBytes(totalUsed)
	stat.Percentage = overall
	return stat
}

func readAnalyticCPUInfo() []analyticCPUInfo {
	infos := []analyticCPUInfo{}
	stats, err := cpu.Info()
	if err != nil {
		return infos
	}
	for _, stat := range stats {
		infos = append(infos, analyticCPUInfo{
			CPU:       stat.CPU,
			VendorID:  stat.VendorID,
			Family:    stat.Family,
			Model:     stat.Model,
			Stepping:  stat.Stepping,
			Cores:     stat.Cores,
			ModelName: stat.ModelName,
			Mhz:       stat.Mhz,
			CacheSize: stat.CacheSize,
			// Windows has no equivalents for physicalId, coreId, flags or
			// microcode; keep their keys with zero values. Expanded entries get
			// a distinct coreId in expandAnalyticCPUInfo.
			PhysicalID: "",
			CoreID:     "",
			Flags:      []string{},
			Microcode:  "",
		})
	}
	logicalCount, err := cpu.Counts(true)
	if err != nil || logicalCount <= 0 {
		logicalCount = runtime.NumCPU()
	}
	return expandAnalyticCPUInfo(infos, logicalCount)
}

func readAnalyticHostInfo() analyticHostInfo {
	hostname, _ := os.Hostname()
	info := analyticHostInfo{
		Hostname:   hostname,
		OS:         runtime.GOOS,
		KernelArch: runtime.GOARCH,
	}
	hostInfo, err := host.Info()
	if err != nil || hostInfo == nil {
		return info
	}
	info.Uptime = hostInfo.Uptime
	info.BootTime = hostInfo.BootTime
	info.Procs = hostInfo.Procs
	info.Platform = hostInfo.Platform
	info.PlatformFamily = hostInfo.PlatformFamily
	info.PlatformVersion = hostInfo.PlatformVersion
	info.KernelVersion = hostInfo.KernelVersion
	info.HostID = hostInfo.HostID
	// Windows does not report virtualization system/role; keep them zero.
	return info
}
