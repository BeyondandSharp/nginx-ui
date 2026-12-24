//go:build windows

package main

import (
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	gopsutilnet "github.com/shirou/gopsutil/v4/net"
)

// readSwapMemory reports the total and used bytes of the Windows paging file.
// gopsutil's VirtualMemory leaves the swap fields unset on Windows.
func readSwapMemory() (total, used uint64) {
	swap, err := mem.SwapMemory()
	if err != nil || swap == nil {
		return 0, 0
	}
	return swap.Total, swap.Used
}

func readMemoryStat() memStat {
	memory, err := mem.VirtualMemory()
	if err != nil || memory == nil {
		return memStat{}
	}
	total := memory.Total
	used := memory.Used
	pressure := 0.0
	if total > 0 {
		pressure = round2(float64(used) / float64(total) * 100)
	}
	swapTotal, swapUsed := readSwapMemory()
	return memStat{
		Total:     humanizeIBytes(total),
		Used:      humanizeIBytes(used),
		Free:      humanizeIBytes(memory.Free),
		Cached:    humanizeIBytes(memory.Cached),
		SwapUsed:  humanizeIBytes(swapUsed),
		SwapTotal: humanizeIBytes(swapTotal),
		Pressure:  pressure,
	}
}

func readUptime() uint64 {
	uptime, err := host.Uptime()
	if err != nil {
		return 0
	}
	return uptime
}

// readLoad returns zero load averages: Windows has no load average metric.
func readLoad() *loadStat {
	return &loadStat{}
}

func readNetwork() netStat {
	counters, err := gopsutilnet.IOCounters(true)
	if err != nil {
		return netStat{}
	}
	counted := countedAnalyticInterfaces()
	total := netStat{Name: "analytic.network"}
	for _, counter := range counters {
		if !counted[counter.Name] {
			continue
		}
		total.BytesRecv += counter.BytesRecv
		total.PacketsRecv += counter.PacketsRecv
		total.BytesSent += counter.BytesSent
		total.PacketsSent += counter.PacketsSent
		// Windows has no fifo counters; error and drop counters keep their zero
		// values per the agent dashboard contract.
	}
	return total
}

func readCPUTimes() (cpuTimes, bool) {
	stats, err := cpu.Times(false)
	if err != nil || len(stats) == 0 {
		return cpuTimes{}, false
	}
	stat := stats[0]
	total := stat.Total()
	return cpuTimes{total: total, busy: total - stat.Idle - stat.Iowait}, true
}
