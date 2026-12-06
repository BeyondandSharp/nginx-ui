package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentproto"
)

// The dashboard data shapes below mirror internal/analytic and
// api/analytic/type.go field for field. The agent cannot import those packages:
// they pull in gopsutil and (through internal/analytic) the database, while the
// standalone agent must stay a few megabytes. Values are collected from /proc
// with the standard library only.
//
// CONTRACT.md §3.3 (R7).

// analyticRecordCapacity is the number of one-second samples kept per series,
// matching internal/analytic's 100-entry ring.
const analyticRecordCapacity = 100

type analyticUsageFloat struct {
	Time  time.Time `json:"x"`
	Usage float64   `json:"y"`
}

type analyticUsageUint struct {
	Time  time.Time `json:"x"`
	Usage uint64    `json:"y"`
}

type analyticCPUStat struct {
	User   float64 `json:"user"`
	System float64 `json:"system"`
	Idle   float64 `json:"idle"`
	Total  float64 `json:"total"`
}

type analyticMemStat struct {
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

type analyticPartitionStat struct {
	Mountpoint string  `json:"mountpoint"`
	Device     string  `json:"device"`
	Fstype     string  `json:"fstype"`
	Total      string  `json:"total"`
	Used       string  `json:"used"`
	Free       string  `json:"free"`
	Percentage float64 `json:"percentage"`
}

type analyticDiskStat struct {
	Total      string                  `json:"total"`
	Used       string                  `json:"used"`
	Percentage float64                 `json:"percentage"`
	Writes     analyticUsageUint       `json:"writes"`
	Reads      analyticUsageUint       `json:"reads"`
	Partitions []analyticPartitionStat `json:"partitions"`
}

// analyticIOStat mirrors gopsutil net.IOCountersStat, which is what
// api/analytic.Stat.Network serializes.
type analyticIOStat struct {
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

// analyticServerStat mirrors api/analytic.Stat, one frame per second on
// GET /api/analytic.
type analyticServerStat struct {
	SampledAt int64            `json:"sampled_at"`
	Uptime    uint64           `json:"uptime"`
	LoadAvg   *loadStat        `json:"loadavg"`
	CPU       analyticCPUStat  `json:"cpu"`
	Memory    analyticMemStat  `json:"memory"`
	Disk      analyticDiskStat `json:"disk"`
	Network   analyticIOStat   `json:"network"`
}

type analyticCPUInfo struct {
	CPU        int32    `json:"cpu"`
	VendorID   string   `json:"vendorId"`
	Family     string   `json:"family"`
	Model      string   `json:"model"`
	Stepping   int32    `json:"stepping"`
	PhysicalID string   `json:"physicalId"`
	CoreID     string   `json:"coreId"`
	Cores      int32    `json:"cores"`
	ModelName  string   `json:"modelName"`
	Mhz        float64  `json:"mhz"`
	CacheSize  int32    `json:"cacheSize"`
	Flags      []string `json:"flags"`
	Microcode  string   `json:"microcode"`
}

type analyticHostInfo struct {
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

type analyticCPURecords struct {
	Info  []analyticCPUInfo    `json:"info"`
	User  []analyticUsageFloat `json:"user"`
	Total []analyticUsageFloat `json:"total"`
}

type analyticNetworkRecords struct {
	Init      analyticIOStat      `json:"init"`
	BytesRecv []analyticUsageUint `json:"bytesRecv"`
	BytesSent []analyticUsageUint `json:"bytesSent"`
}

type analyticDiskIORecords struct {
	Writes []analyticUsageUint `json:"writes"`
	Reads  []analyticUsageUint `json:"reads"`
}

// analyticInitResponse mirrors api/analytic.InitResp.
type analyticInitResponse struct {
	Host        analyticHostInfo       `json:"host"`
	IPAddresses []string               `json:"ip_addresses"`
	CPU         analyticCPURecords     `json:"cpu"`
	Network     analyticNetworkRecords `json:"network"`
	DiskIO      analyticDiskIORecords  `json:"disk_io"`
	Memory      analyticMemStat        `json:"memory"`
	Disk        analyticDiskStat       `json:"disk"`
	LoadAvg     *loadStat              `json:"loadavg"`
}

type analyticRuntimeVersion struct {
	Version    string `json:"version"`
	BuildID    int    `json:"build_id"`
	TotalBuild int    `json:"total_build"`
	ShortHash  string `json:"short_hash"`
}

type analyticRuntimeInfo struct {
	OS         string                  `json:"os"`
	Arch       string                  `json:"arch"`
	ExPath     string                  `json:"ex_path"`
	CurVersion *analyticRuntimeVersion `json:"cur_version"`
	InDocker   bool                    `json:"in_docker"`
}

// analyticNodeInfo mirrors internal/analytic.NodeInfo.
type analyticNodeInfo struct {
	NodeRuntimeInfo analyticRuntimeInfo `json:"node_runtime_info"`
	Version         string              `json:"version"`
	CPUNum          int                 `json:"cpu_num"`
	MemoryTotal     string              `json:"memory_total"`
	DiskTotal       string              `json:"disk_total"`
	AgentMode       bool                `json:"agent_mode"`
	AgentProtocol   int                 `json:"agent_protocol"`
}

// analyticNodeStat mirrors internal/analytic.NodeStat.
type analyticNodeStat struct {
	AvgLoad           *loadStat      `json:"avg_load"`
	CPUPercent        float64        `json:"cpu_percent"`
	MemoryPercent     float64        `json:"memory_percent"`
	DiskPercent       float64        `json:"disk_percent"`
	Network           analyticIOStat `json:"network"`
	Status            bool           `json:"status"`
	ResponseAt        time.Time      `json:"response_at"`
	UpstreamStatusMap map[string]any `json:"upstream_status_map"`
}

// analyticNodeFrame is the frame the controller's node record loop can decode
// into analytic.Node: NodeInfo + NodeStat flattened. It is the same data
// GET /api/analytic/intro sends on its full-info tick.
type analyticNodeFrame struct {
	analyticNodeInfo
	analyticNodeStat
}

type analyticCPUTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal, guest, guestNice float64
}

func (c analyticCPUTimes) total() float64 {
	return c.user + c.nice + c.system + c.idle + c.iowait + c.irq +
		c.softirq + c.steal + c.guest + c.guestNice
}

// analyticRecorder keeps the 1-second history the dashboard charts read.
type analyticRecorder struct {
	mu sync.Mutex

	cpuUser  []analyticUsageFloat
	cpuTotal []analyticUsageFloat

	netRecv []analyticUsageUint
	netSent []analyticUsageUint

	diskWrites []analyticUsageUint
	diskReads  []analyticUsageUint

	lastCPU      analyticCPUTimes
	haveCPU      bool
	lastCPUUser  float64
	lastCPUTotal float64

	lastNetRecv     uint64
	lastNetSent     uint64
	lastNetSampleAt time.Time

	lastDiskReads  uint64
	lastDiskWrites uint64
}

// newAnalyticRecorder seeds the ring buffers the same way
// internal/analytic.Initialize does, so the dashboard has a full window as soon
// as the agent starts.
func newAnalyticRecorder() *analyticRecorder {
	recorder := &analyticRecorder{}
	now := time.Now()
	for index := analyticRecordCapacity; index > 0; index-- {
		sampledAt := now.Add(time.Duration(-index) * time.Second)
		recorder.cpuUser = append(recorder.cpuUser, analyticUsageFloat{Time: sampledAt})
		recorder.cpuTotal = append(recorder.cpuTotal, analyticUsageFloat{Time: sampledAt})
		recorder.netRecv = append(recorder.netRecv, analyticUsageUint{Time: sampledAt})
		recorder.netSent = append(recorder.netSent, analyticUsageUint{Time: sampledAt})
		recorder.diskWrites = append(recorder.diskWrites, analyticUsageUint{Time: sampledAt})
		recorder.diskReads = append(recorder.diskReads, analyticUsageUint{Time: sampledAt})
	}
	network := readAnalyticNetwork()
	recorder.lastNetRecv = network.BytesRecv
	recorder.lastNetSent = network.BytesSent
	recorder.lastNetSampleAt = now
	recorder.lastDiskReads, recorder.lastDiskWrites = readDiskIOCounters()
	if times, ok := readAnalyticCPUTimes(); ok {
		recorder.lastCPU = times
		recorder.haveCPU = true
	}
	return recorder
}

// run samples once per second until the context is cancelled.
func (r *analyticRecorder) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.record(time.Now())
		}
	}
}

func (r *analyticRecorder) record(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()

	user, total := 0.0, 0.0
	if times, ok := readAnalyticCPUTimes(); ok {
		if r.haveCPU {
			user, total = calculateAnalyticCPUUsage(r.lastCPU, times)
		}
		r.lastCPU = times
		r.haveCPU = true
	}
	r.lastCPUUser, r.lastCPUTotal = user, total
	r.cpuUser = trimUsageFloat(append(r.cpuUser, analyticUsageFloat{Time: now, Usage: user}))
	r.cpuTotal = trimUsageFloat(append(r.cpuTotal, analyticUsageFloat{Time: now, Usage: total}))

	network := readAnalyticNetwork()
	elapsed := now.Sub(r.lastNetSampleAt)
	recv := calculateAnalyticBytesPerSecond(network.BytesRecv, r.lastNetRecv, elapsed)
	sent := calculateAnalyticBytesPerSecond(network.BytesSent, r.lastNetSent, elapsed)
	r.netRecv = trimUsageUint(append(r.netRecv, analyticUsageUint{Time: now, Usage: recv}))
	r.netSent = trimUsageUint(append(r.netSent, analyticUsageUint{Time: now, Usage: sent}))
	r.lastNetRecv = network.BytesRecv
	r.lastNetSent = network.BytesSent
	r.lastNetSampleAt = now

	reads, writes := readDiskIOCounters()
	r.diskReads = trimUsageUint(append(r.diskReads, analyticUsageUint{
		Time:  now,
		Usage: saturatingDelta(reads, r.lastDiskReads),
	}))
	r.diskWrites = trimUsageUint(append(r.diskWrites, analyticUsageUint{
		Time:  now,
		Usage: saturatingDelta(writes, r.lastDiskWrites),
	}))
	r.lastDiskReads = reads
	r.lastDiskWrites = writes
}

func trimUsageFloat(records []analyticUsageFloat) []analyticUsageFloat {
	if len(records) > analyticRecordCapacity {
		return records[1:]
	}
	return records
}

func trimUsageUint(records []analyticUsageUint) []analyticUsageUint {
	if len(records) > analyticRecordCapacity {
		return records[1:]
	}
	return records
}

func saturatingDelta(current, previous uint64) uint64 {
	if current < previous {
		return 0
	}
	return current - previous
}

func calculateAnalyticBytesPerSecond(current, previous uint64, elapsed time.Duration) uint64 {
	if current < previous || elapsed <= 0 {
		return 0
	}
	return uint64(float64(current-previous) / elapsed.Seconds())
}

func (r *analyticRecorder) lastCPUPercent() (user, total float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastCPUUser, r.lastCPUTotal
}

func (r *analyticRecorder) snapshot() (
	cpuUser, cpuTotal []analyticUsageFloat,
	netRecv, netSent []analyticUsageUint,
	diskWrites, diskReads []analyticUsageUint,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cpuUser = append([]analyticUsageFloat(nil), r.cpuUser...)
	cpuTotal = append([]analyticUsageFloat(nil), r.cpuTotal...)
	netRecv = append([]analyticUsageUint(nil), r.netRecv...)
	netSent = append([]analyticUsageUint(nil), r.netSent...)
	diskWrites = append([]analyticUsageUint(nil), r.diskWrites...)
	diskReads = append([]analyticUsageUint(nil), r.diskReads...)
	return
}

func (r *analyticRecorder) lastDiskUsage() (reads, writes analyticUsageUint) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.diskReads) > 0 {
		reads = r.diskReads[len(r.diskReads)-1]
	}
	if len(r.diskWrites) > 0 {
		writes = r.diskWrites[len(r.diskWrites)-1]
	}
	return
}

// analytics returns the dashboard recorder, creating it lazily for tests that
// construct a server without main's background sampler.
func (s *server) analytics() *analyticRecorder {
	s.analyticOnce.Do(func() {
		if s.analytic == nil {
			s.analytic = newAnalyticRecorder()
		}
	})
	return s.analytic
}

func (s *server) handleAnalyticInit(w http.ResponseWriter, r *http.Request) {
	recorder := s.analytics()
	cpuUser, cpuTotal, netRecv, netSent, diskWrites, diskReads := recorder.snapshot()
	memory := readAnalyticMemoryStat()
	disk := s.analyticDiskStat(recorder)

	writeJSON(w, http.StatusOK, analyticInitResponse{
		Host:        readAnalyticHostInfo(),
		IPAddresses: readAnalyticIPAddresses(),
		CPU: analyticCPURecords{
			Info:  readAnalyticCPUInfo(),
			User:  cpuUser,
			Total: cpuTotal,
		},
		Network: analyticNetworkRecords{
			Init:      readAnalyticNetwork(),
			BytesRecv: netRecv,
			BytesSent: netSent,
		},
		DiskIO: analyticDiskIORecords{
			Writes: diskWrites,
			Reads:  diskReads,
		},
		Memory:  memory,
		Disk:    disk,
		LoadAvg: readLoad(),
	})
}

// handleAnalyticStream streams one api/analytic.Stat frame per second.
func (s *server) handleAnalyticStream(w http.ResponseWriter, r *http.Request) {
	conn, err := upgradeWebSocket(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return
	}
	defer conn.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadFrame(); err != nil {
				return
			}
		}
	}()

	recorder := s.analytics()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := conn.WriteJSON(s.analyticServerStat(recorder)); err != nil {
			return
		}
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

// handleAnalyticNodes streams the same node-map shape the controller's
// /api/analytic/nodes serves, with this agent as the only entry. The controller
// keys its node map by its own node ID; the agent has no such ID, so the single
// entry uses the placeholder key "0" and the controller maps it when it
// dispatches the request.
func (s *server) handleAnalyticNodes(w http.ResponseWriter, r *http.Request) {
	conn, err := upgradeWebSocket(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return
	}
	defer conn.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadFrame(); err != nil {
				return
			}
		}
	}()

	recorder := s.analytics()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		frame := map[string]analyticNodeFrame{"0": s.analyticNodeFrame(recorder)}
		if err := conn.WriteJSON(frame); err != nil {
			return
		}
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *server) analyticServerStat(recorder *analyticRecorder) analyticServerStat {
	user, total := recorder.lastCPUPercent()
	return analyticServerStat{
		SampledAt: time.Now().UnixMilli(),
		Uptime:    readUptime(),
		LoadAvg:   readLoad(),
		CPU: analyticCPUStat{
			User:   round2(user),
			System: round2(total - user),
			Idle:   round2(100 - total),
			Total:  round2(total),
		},
		Memory:  readAnalyticMemoryStat(),
		Disk:    s.analyticDiskStat(recorder),
		Network: readAnalyticNetwork(),
	}
}

func (s *server) analyticDiskStat(recorder *analyticRecorder) analyticDiskStat {
	stat := readAnalyticDiskUsage()
	stat.Reads, stat.Writes = recorder.lastDiskUsage()
	return stat
}

func (s *server) analyticNodeFrame(recorder *analyticRecorder) analyticNodeFrame {
	memory := readAnalyticMemoryStat()
	disk := s.analyticDiskStat(recorder)
	nodeInfo := analyticNodeInfo{
		NodeRuntimeInfo: analyticRuntimeInfo{
			OS:     runtime.GOOS,
			Arch:   runtime.GOARCH,
			ExPath: executablePath(),
			CurVersion: &analyticRuntimeVersion{
				Version: agentVersion(),
			},
			InDocker: inDocker(),
		},
		Version:       agentVersion(),
		CPUNum:        cpuCount(),
		MemoryTotal:   memory.Total,
		DiskTotal:     disk.Total,
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
	}
	nodeStat := analyticNodeStat{
		AvgLoad:           readLoad(),
		CPUPercent:        recorder.lastCPUPercentValue(),
		MemoryPercent:     memory.Pressure,
		DiskPercent:       disk.Percentage,
		Network:           readAnalyticNetwork(),
		Status:            true,
		ResponseAt:        time.Now(),
		UpstreamStatusMap: map[string]any{},
	}
	return analyticNodeFrame{analyticNodeInfo: nodeInfo, analyticNodeStat: nodeStat}
}

func (r *analyticRecorder) lastCPUPercentValue() float64 {
	_, total := r.lastCPUPercent()
	return round2(total)
}

// --- /proc readers -------------------------------------------------------

func readAnalyticCPUTimes() (analyticCPUTimes, bool) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return analyticCPUTimes{}, false
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return analyticCPUTimes{}, false
		}
		values := make([]float64, 10)
		for index := 0; index < len(values) && index+1 < len(fields); index++ {
			parsed, err := strconv.ParseFloat(fields[index+1], 64)
			if err != nil {
				return analyticCPUTimes{}, false
			}
			values[index] = parsed
		}
		return analyticCPUTimes{
			user:      values[0],
			nice:      values[1],
			system:    values[2],
			idle:      values[3],
			iowait:    values[4],
			irq:       values[5],
			softirq:   values[6],
			steal:     values[7],
			guest:     values[8],
			guestNice: values[9],
		}, true
	}
	return analyticCPUTimes{}, false
}

// calculateAnalyticCPUUsage mirrors internal/analytic.calculateCPUUsage.
func calculateAnalyticCPUUsage(before, after analyticCPUTimes) (user, total float64) {
	beforeTotal := before.total() - before.guest - before.guestNice
	afterTotal := after.total() - after.guest - after.guestNice
	elapsed := afterTotal - beforeTotal
	busy := (afterTotal - after.idle - after.iowait) - (beforeTotal - before.idle - before.iowait)
	if elapsed <= 0 || busy <= 0 {
		return 0, 0
	}
	user = clampPercent((after.user - before.user) / elapsed * 100)
	total = clampPercent(busy / elapsed * 100)
	return user, total
}

func clampPercent(value float64) float64 {
	return min(100, max(0, value))
}

func readAnalyticNetwork() analyticIOStat {
	counted := countedAnalyticInterfaces()
	stat := analyticIOStat{Name: "analytic.network"}
	file, err := os.Open("/proc/net/dev")
	if err != nil {
		return stat
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	line := 0
	for scanner.Scan() {
		line++
		if line <= 2 {
			continue
		}
		parts := strings.SplitN(scanner.Text(), ":", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if !counted[name] {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 16 {
			continue
		}
		number := func(index int) uint64 {
			value, err := strconv.ParseUint(fields[index], 10, 64)
			if err != nil {
				return 0
			}
			return value
		}
		stat.BytesRecv += number(0)
		stat.PacketsRecv += number(1)
		stat.Errin += number(2)
		stat.Dropin += number(3)
		stat.Fifoin += number(4)
		stat.BytesSent += number(8)
		stat.PacketsSent += number(9)
		stat.Errout += number(10)
		stat.Dropout += number(11)
		stat.Fifoout += number(12)
	}
	return stat
}

func countedAnalyticInterfaces() map[string]bool {
	interfaces, err := net.Interfaces()
	if err != nil {
		return map[string]bool{}
	}
	counted := make(map[string]bool, len(interfaces))
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualAnalyticInterface(iface.Name) {
			continue
		}
		if len(iface.HardwareAddr) == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		if hasUsableAnalyticUnicastIP(addrs) {
			counted[iface.Name] = true
		}
	}
	return counted
}

func readAnalyticIPAddresses() []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return []string{}
	}
	seen := make(map[string]struct{})
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualAnalyticInterface(iface.Name) || len(iface.HardwareAddr) == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip := usableAnalyticIP(addr)
			if ip == nil {
				continue
			}
			seen[ip.String()] = struct{}{}
		}
	}
	addresses := make([]string, 0, len(seen))
	for address := range seen {
		addresses = append(addresses, address)
	}
	sort.Strings(addresses)
	return addresses
}

func hasUsableAnalyticUnicastIP(addrs []net.Addr) bool {
	for _, addr := range addrs {
		if usableAnalyticIP(addr) != nil {
			return true
		}
	}
	return false
}

func usableAnalyticIP(addr net.Addr) net.IP {
	ip, _, err := net.ParseCIDR(addr.String())
	if err != nil || !ip.IsGlobalUnicast() {
		return nil
	}
	if ip.IsLinkLocalUnicast() || ip.IsLoopback() || ip.IsMulticast() || ip.IsUnspecified() {
		return nil
	}
	if isReservedAnalyticIP(ip) {
		return nil
	}
	return ip
}

// isVirtualAnalyticInterface mirrors internal/analytic.isVirtualInterface.
func isVirtualAnalyticInterface(name string) bool {
	patterns := []string{
		"veth", "virbr", "vnet", "vmnet", "vboxnet", "docker",
		"br-", "bridge", "tun", "tap", "dummy",
		"vpn", "ipsec", "gre", "sit", "vlan", "virt",
		"wg", "vmk", "ib", "vxlan", "geneve", "ovs",
		"hyperv", "hyper-v", "awdl", "llw", "utun",
		"vpn", "zt", "zerotier", "wireguard",
	}
	lower := strings.ToLower(name)
	for _, pattern := range patterns {
		if strings.Contains(lower, pattern) {
			return true
		}
	}
	return false
}

// isReservedAnalyticIP mirrors internal/analytic.isReservedIP.
func isReservedAnalyticIP(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		switch {
		case ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2:
			return true
		case ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100:
			return true
		case ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113:
			return true
		case ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19):
			return true
		case ip4[0] >= 240:
			return true
		case ip4[0] == 100 && (ip4[1]&0xC0) == 64:
			return true
		}
		return false
	}
	if ip.To16() != nil {
		switch {
		case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8:
			return true
		case (ip[0] & 0xfe) == 0xfc:
			return true
		case ip[0] == 0x20 && ip[1] == 0x02:
			return true
		case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && ip[3] == 0x00:
			return true
		case ip[0] == 0xfe && (ip[1]&0xc0) == 0xc0:
			return true
		case ip[0] == 0x3f && ip[1] == 0xfe:
			return true
		case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && (ip[3]&0xf0) == 0x10:
			return true
		case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && (ip[3]&0xf0) == 0x20:
			return true
		}
	}
	return false
}

func readDiskIOCounters() (reads, writes uint64) {
	file, err := os.Open("/proc/diskstats")
	if err != nil {
		return 0, 0
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 14 {
			continue
		}
		readCount, readErr := strconv.ParseUint(fields[3], 10, 64)
		writeCount, writeErr := strconv.ParseUint(fields[7], 10, 64)
		if readErr != nil || writeErr != nil {
			continue
		}
		reads += readCount
		writes += writeCount
	}
	return reads, writes
}

func readAnalyticMemoryStat() analyticMemStat {
	values, err := readMeminfoBytes()
	if err != nil {
		return analyticMemStat{}
	}
	total := values["MemTotal"]
	available, hasAvailable := values["MemAvailable"]
	cached := values["Cached"] + values["SReclaimable"]
	free := values["MemFree"]
	if !hasAvailable {
		available = cached + free
	}
	used := uint64(0)
	if total > available {
		used = total - available
	}
	swapTotal := values["SwapTotal"]
	swapFree := values["SwapFree"]
	swapUsed := uint64(0)
	if swapTotal > swapFree {
		swapUsed = swapTotal - swapFree
	}
	swapPercent := round2(100 * float64(swapTotal-swapFree) / max(float64(swapTotal), 1))
	pressure := 0.0
	if total > 0 {
		pressure = round2(float64(used) / float64(total) * 100)
	}
	return analyticMemStat{
		Total:       humanizeIBytes(total),
		Used:        humanizeIBytes(used),
		Cached:      humanizeIBytes(cached),
		Free:        humanizeIBytes(free),
		SwapUsed:    humanizeIBytes(swapUsed),
		SwapTotal:   humanizeIBytes(swapTotal),
		SwapCached:  humanizeIBytes(values["SwapCached"]),
		SwapPercent: swapPercent,
		Pressure:    pressure,
	}
}

func readMeminfoBytes() (map[string]uint64, error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	values := make(map[string]uint64, 64)
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		values[key] = value * 1024
	}
	return values, nil
}

var analyticVirtualFilesystems = map[string]bool{
	"proc": true, "sysfs": true, "devfs": true, "devpts": true, "tmpfs": true,
	"debugfs": true, "securityfs": true, "cgroup": true, "cgroup2": true,
	"pstore": true, "bpf": true, "tracefs": true, "hugetlbfs": true,
	"mqueue": true, "overlay": true, "autofs": true, "binfmt_misc": true,
	"configfs": true, "fusectl": true, "rpc_pipefs": true, "selinuxfs": true,
	"systemd-1": true, "none": true, "nfs": true, "nfs4": true, "cifs": true,
	"smb": true, "smbfs": true, "afpfs": true, "webdav": true, "ftpfs": true,
}

func readAnalyticDiskUsage() analyticDiskStat {
	stat := analyticDiskStat{Partitions: []analyticPartitionStat{}}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return stat
	}
	var totalSize, totalUsed uint64
	seen := make(map[uint64]struct{})

	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		device := unescapeMountField(fields[0])
		mountpoint := unescapeMountField(fields[1])
		fstype := fields[2]
		if analyticVirtualFilesystems[fstype] {
			continue
		}
		var filesystem syscall.Statfs_t
		if err := syscall.Statfs(mountpoint, &filesystem); err != nil {
			continue
		}
		blockSize := uint64(filesystem.Bsize)
		total := filesystem.Blocks * blockSize
		free := filesystem.Bfree * blockSize
		used := uint64(0)
		if total > free {
			used = total - free
		}
		percentage := 0.0
		if total > 0 {
			percentage = round2(float64(used) / float64(total) * 100)
		}
		stat.Partitions = append(stat.Partitions, analyticPartitionStat{
			Mountpoint: mountpoint,
			Device:     device,
			Fstype:     fstype,
			Total:      humanizeIBytes(total),
			Used:       humanizeIBytes(used),
			Free:       humanizeIBytes(free),
			Percentage: percentage,
		})

		var fileInfo syscall.Stat_t
		if err := syscall.Stat(mountpoint, &fileInfo); err == nil {
			if _, ok := seen[fileInfo.Dev]; ok {
				continue
			}
			seen[fileInfo.Dev] = struct{}{}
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

func unescapeMountField(value string) string {
	if !strings.Contains(value, "\\") {
		return value
	}
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		if value[index] == '\\' && index+3 < len(value) {
			code, err := strconv.ParseUint(value[index+1:index+4], 8, 8)
			if err == nil {
				builder.WriteByte(byte(code))
				index += 3
				continue
			}
		}
		builder.WriteByte(value[index])
	}
	return builder.String()
}

func readAnalyticCPUInfo() []analyticCPUInfo {
	infos := []analyticCPUInfo{}
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return infos
	}
	for _, block := range strings.Split(string(raw), "\n\n") {
		fields := make(map[string]string)
		for _, line := range strings.Split(block, "\n") {
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
		if _, ok := fields["processor"]; !ok {
			continue
		}
		cpu, _ := strconv.ParseInt(fields["processor"], 10, 32)
		family, _ := strconv.ParseInt(fields["cpu family"], 10, 32)
		model, _ := strconv.ParseInt(fields["model"], 10, 32)
		stepping, _ := strconv.ParseInt(fields["stepping"], 10, 32)
		cores, _ := strconv.ParseInt(fields["cpu cores"], 10, 32)
		mhz, _ := strconv.ParseFloat(fields["cpu MHz"], 64)
		infos = append(infos, analyticCPUInfo{
			CPU:        int32(cpu),
			VendorID:   fields["vendor_id"],
			Family:     strconv.FormatInt(family, 10),
			Model:      strconv.FormatInt(model, 10),
			Stepping:   int32(stepping),
			PhysicalID: fields["physical id"],
			CoreID:     fields["core id"],
			Cores:      int32(cores),
			ModelName:  fields["model name"],
			Mhz:        mhz,
			CacheSize:  parseCacheSizeKB(fields["cache size"]),
			Flags:      strings.Fields(fields["flags"]),
			Microcode:  fields["microcode"],
		})
	}
	return infos
}

func parseCacheSizeKB(value string) int32 {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0
	}
	parsed, err := strconv.ParseInt(fields[0], 10, 32)
	if err != nil {
		return 0
	}
	return int32(parsed)
}

func readAnalyticHostInfo() analyticHostInfo {
	hostname, _ := os.Hostname()
	uptime := readUptime()
	platform, family, version := readOSRelease()
	// The controller's handler maps these two spellings for display.
	switch platform {
	case "ubuntu":
		platform = "Ubuntu"
	case "centos":
		platform = "CentOS"
	}
	return analyticHostInfo{
		Hostname:        hostname,
		Uptime:          uptime,
		BootTime:        readBootTime(uptime),
		Procs:           readProcessCount(),
		OS:              runtime.GOOS,
		Platform:        platform,
		PlatformFamily:  family,
		PlatformVersion: version,
		KernelVersion:   strings.TrimSpace(readFileString("/proc/sys/kernel/osrelease")),
		KernelArch:      runtime.GOARCH,
		HostID:          readHostID(),
	}
}

func readBootTime(uptime uint64) uint64 {
	raw, err := os.ReadFile("/proc/stat")
	if err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "btime ") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				break
			}
			if boot, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				return boot
			}
			break
		}
	}
	now := uint64(time.Now().Unix())
	if now > uptime {
		return now - uptime
	}
	return 0
}

func readProcessCount() uint64 {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	var count uint64
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(entry.Name()); err == nil {
			count++
		}
	}
	return count
}

func readOSRelease() (platform, family, version string) {
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil {
		raw, err = os.ReadFile("/usr/lib/os-release")
		if err != nil {
			return "", "", ""
		}
	}
	values := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	platform = strings.ToLower(values["ID"])
	version = values["VERSION_ID"]
	if like := strings.Fields(values["ID_LIKE"]); len(like) > 0 {
		family = strings.ToLower(like[0])
	}
	switch platform {
	case "debian", "ubuntu", "linuxmint", "raspbian", "kylin", "cumuluslinux", "uos", "deepin":
		family = "debian"
	case "fedora":
		family = "fedora"
	case "oracle", "centos", "redhat", "scientific", "amazon", "xenserver", "cloudlinux", "rocky", "almalinux":
		family = "rhel"
	case "suse", "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles", "sled":
		family = "suse"
	case "gentoo":
		family = "gentoo"
	case "slackware":
		family = "slackware"
	case "arch":
		family = "arch"
	case "alpine":
		family = "alpine"
	case "nixos":
		family = "nixos"
	}
	return platform, family, version
}

func readHostID() string {
	if value := strings.ToLower(strings.TrimSpace(readFileString("/sys/class/dmi/id/product_uuid"))); value != "" {
		return value
	}
	if value := strings.TrimSpace(readFileString("/etc/machine-id")); len(value) == 32 {
		return value[0:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:32]
	}
	return strings.ToLower(strings.TrimSpace(readFileString("/proc/sys/kernel/random/boot_id")))
}

func readFileString(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(raw)
}
