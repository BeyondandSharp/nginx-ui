// Command nginx-metrics-history-module samples host metrics on the node and
// keeps the history there. The controller only asks for the latest sample or a
// range; it no longer records the dashboard history itself.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"net"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type usage struct {
	X string  `json:"x"`
	Y float64 `json:"y"`
}

type cpuInfo struct {
	CPU        int     `json:"cpu"`
	VendorID   string  `json:"vendorId"`
	Family     string  `json:"family"`
	Model      string  `json:"model"`
	Stepping   int32   `json:"stepping"`
	PhysicalID string  `json:"physicalId"`
	CoreID     string  `json:"coreId"`
	Cores      int32   `json:"cores"`
	ModelName  string  `json:"modelName"`
	Mhz        float64 `json:"mhz"`
	CacheSize  int32   `json:"cacheSize"`
}

type hostInfo struct {
	Hostname             string `json:"hostname"`
	Uptime               uint64 `json:"uptime"`
	BootTime             uint64 `json:"bootTime"`
	Procs                uint64 `json:"procs"`
	OS                   string `json:"os"`
	Platform             string `json:"platform"`
	PlatformFamily       string `json:"platformFamily"`
	PlatformVersion      string `json:"platformVersion"`
	KernelVersion        string `json:"kernelVersion"`
	KernelArch           string `json:"kernelArch"`
	VirtualizationSystem string `json:"virtualizationSystem"`
	VirtualizationRole   string `json:"virtualizationRole"`
	HostID               string `json:"hostId"`
}

type counters struct {
	Name        string `json:"name"`
	BytesSent   uint64 `json:"bytesSent"`
	BytesRecv   uint64 `json:"bytesRecv"`
	PacketsSent uint64 `json:"packetsSent"`
	PacketsRecv uint64 `json:"packetsRecv"`
	Errin       uint64 `json:"errin"`
	Errout      uint64 `json:"errout"`
	Dropin      uint64 `json:"dropin"`
	Dropout     uint64 `json:"dropout"`
	Fifoin      uint64 `json:"fifoin"`
	Fifoout     uint64 `json:"fifoout"`
}

type partition struct {
	Mountpoint string  `json:"mountpoint"`
	Device     string  `json:"device"`
	Fstype     string  `json:"fstype"`
	Total      string  `json:"total"`
	Used       string  `json:"used"`
	Free       string  `json:"free"`
	Percentage float64 `json:"percentage"`
}

type diskStat struct {
	Total      string      `json:"total"`
	Used       string      `json:"used"`
	Percentage float64     `json:"percentage"`
	Writes     usage       `json:"writes"`
	Reads      usage       `json:"reads"`
	Partitions []partition `json:"partitions"`
}

type memStat struct {
	Total       string  `json:"total"`
	Used        string  `json:"used"`
	Cached      string  `json:"cached"`
	Free        string  `json:"free"`
	SwapUsed    string  `json:"swap_used"`
	SwapTotal   string  `json:"swap_total"`
	SwapCached  string  `json:"swap_cached"`
	SwapPercent float64 `json:"swap_percent"`
	Pressure    float64 `json:"pressure"`
}

type sample struct {
	Timestamp   int64    `json:"timestamp"`
	Host        hostInfo `json:"host"`
	IPAddresses []string `json:"ip_addresses"`
	CPU         struct {
		Info  []cpuInfo `json:"info"`
		User  []usage   `json:"user"`
		Total []usage   `json:"total"`
	} `json:"cpu"`
	Network struct {
		Init      counters `json:"init"`
		BytesRecv []usage  `json:"bytesRecv"`
		BytesSent []usage  `json:"bytesSent"`
	} `json:"network"`
	DiskIO struct {
		Writes []usage `json:"writes"`
		Reads  []usage `json:"reads"`
	} `json:"disk_io"`
	Disk    diskStat `json:"disk"`
	Memory  memStat  `json:"memory"`
	Loadavg struct {
		Load1  float64 `json:"load1"`
		Load5  float64 `json:"load5"`
		Load15 float64 `json:"load15"`
	} `json:"loadavg"`
}

var historyMu sync.Mutex

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(map[string]any{"error": "invalid request"})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) any {
	switch req.Action {
	case "metrics.init", "metrics.sample":
		s, err := collect()
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		appendHistory(s)
		return s
	case "metrics.history":
		return map[string]any{"samples": readHistory()}
	default:
		return map[string]any{"error": "unsupported action " + req.Action}
	}
}

func collect() (sample, error) {
	var s sample
	s.Timestamp = time.Now().Unix()
	if info, err := host.Info(); err == nil {
		s.Host = hostInfo{Hostname: info.Hostname, Uptime: info.Uptime, BootTime: info.BootTime, Procs: info.Procs, OS: info.OS, Platform: info.Platform, PlatformFamily: info.PlatformFamily, PlatformVersion: info.PlatformVersion, KernelVersion: info.KernelVersion, KernelArch: info.KernelArch, VirtualizationSystem: info.VirtualizationSystem, VirtualizationRole: info.VirtualizationRole, HostID: info.HostID}
	}
	if infos, err := cpu.Info(); err == nil {
		for _, item := range infos {
			s.CPU.Info = append(s.CPU.Info, cpuInfo{CPU: int(item.CPU), VendorID: item.VendorID, Family: item.Family, Model: item.Model, Stepping: item.Stepping, PhysicalID: item.PhysicalID, CoreID: item.CoreID, Cores: item.Cores, ModelName: item.ModelName, Mhz: item.Mhz, CacheSize: item.CacheSize})
		}
	}
	if percent, err := cpu.Percent(0, false); err == nil && len(percent) > 0 {
		point := usage{X: time.Now().Format(time.RFC3339), Y: percent[0]}
		s.CPU.User = []usage{point}
		s.CPU.Total = []usage{point}
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		s.Memory = memStat{Total: human(vm.Total), Used: human(vm.Used), Cached: human(vm.Cached), Free: human(vm.Free), SwapTotal: human(vm.SwapTotal), SwapUsed: human(vm.SwapTotal - vm.SwapFree)}
		if vm.SwapTotal > 0 {
			s.Memory.SwapPercent = float64(vm.SwapTotal-vm.SwapFree) * 100 / float64(vm.SwapTotal)
		}
	}
	if parts, err := disk.Partitions(false); err == nil {
		for _, part := range parts {
			if usage, err := disk.Usage(part.Mountpoint); err == nil {
				s.Disk.Partitions = append(s.Disk.Partitions, partition{Mountpoint: usage.Path, Device: part.Device, Fstype: part.Fstype, Total: human(usage.Total), Used: human(usage.Used), Free: human(usage.Free), Percentage: usage.UsedPercent})
			}
		}
	}
	if usage, err := disk.Usage("/"); err == nil {
		s.Disk.Total = human(usage.Total)
		s.Disk.Used = human(usage.Used)
		s.Disk.Percentage = usage.UsedPercent
	}
	if io, err := disk.IOCounters(); err == nil {
		var reads, writes uint64
		for _, item := range io {
			reads += item.ReadBytes
			writes += item.WriteBytes
		}
		s.Disk.Reads = usage{X: time.Now().Format(time.RFC3339), Y: float64(reads)}
		s.Disk.Writes = usage{X: time.Now().Format(time.RFC3339), Y: float64(writes)}
	}
	if counters, err := gnet.IOCounters(false); err == nil && len(counters) > 0 {
		item := counters[0]
		s.Network.Init = countersFrom(item)
		s.Network.BytesRecv = []usage{{X: time.Now().Format(time.RFC3339), Y: float64(item.BytesRecv)}}
		s.Network.BytesSent = []usage{{X: time.Now().Format(time.RFC3339), Y: float64(item.BytesSent)}}
	}
	if avg, err := load.Avg(); err == nil {
		s.Loadavg.Load1 = avg.Load1
		s.Loadavg.Load5 = avg.Load5
		s.Loadavg.Load15 = avg.Load15
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			s.IPAddresses = append(s.IPAddresses, addr.String())
		}
	}
	return s, nil
}

func countersFrom(item gnet.IOCountersStat) counters {
	return counters{Name: item.Name, BytesSent: item.BytesSent, BytesRecv: item.BytesRecv, PacketsSent: item.PacketsSent, PacketsRecv: item.PacketsRecv, Errin: item.Errin, Errout: item.Errout, Dropin: item.Dropin, Dropout: item.Dropout, Fifoin: item.Fifoin, Fifoout: item.Fifoout}
}

func human(bytes uint64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := uint64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func historyPath() string {
	dir := os.Getenv("NGINX_UI_MODULE_DATA_DIR")
	if dir == "" {
		dir = "."
	}
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, "metrics-history.json")
}

func appendHistory(s sample) {
	historyMu.Lock()
	defer historyMu.Unlock()
	items := readHistory()
	items = append(items, s)
	if len(items) > 3600 {
		items = items[len(items)-3600:]
	}
	raw, err := json.Marshal(items)
	if err == nil {
		_ = os.WriteFile(historyPath(), raw, 0o600)
	}
}

func readHistory() []sample {
	raw, err := os.ReadFile(historyPath())
	if err != nil {
		return []sample{}
	}
	var items []sample
	if json.Unmarshal(raw, &items) != nil {
		return []sample{}
	}
	return items
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
