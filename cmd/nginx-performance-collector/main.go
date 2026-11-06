// Command nginx-performance-collector is the optional runtime-agent module for
// nginx performance monitoring. It only collects raw local facts and writes one
// JSON snapshot to stdout; parsing and aggregation belong to the controller.
package main

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

const defaultStubURL = "http://127.0.0.1:51820/stub_status"

func main() {
	// A persistent worker avoids one process per dashboard tick. The one-shot
	// path stays for older agents that collect by executing the module once.
	if os.Getenv("NGINX_UI_MODULE_WORKER") == "1" {
		runWorker()
		return
	}
	var request collectorapi.CollectRequest
	_ = json.NewDecoder(os.Stdin).Decode(&request)
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(collect(request)); err != nil {
		fmt.Fprintln(os.Stderr, "encode snapshot:", err)
		os.Exit(1)
	}
}

type workerRequest struct {
	Action string `json:"action"`
	Params struct {
		Include []string              `json:"include"`
		Targets []collectorapi.Target `json:"targets"`
	} `json:"params"`
}

func runWorker() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		var request workerRequest
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			writeWorkerResult(false, err.Error(), nil)
			continue
		}
		if request.Action != "collect" {
			writeWorkerResult(false, "unsupported action", nil)
			continue
		}
		snapshot := collect(collectorapi.CollectRequest{
			Include: request.Params.Include,
			Targets: request.Params.Targets,
		})
		writeWorkerResult(true, "", snapshot)
	}
}

func writeWorkerResult(ok bool, message string, snapshot any) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	result := map[string]any{"ok": ok}
	if message != "" {
		result["error"] = message
	}
	if snapshot != nil {
		result["snapshot"] = snapshot
	}
	_ = encoder.Encode(result)
}

func collect(request collectorapi.CollectRequest) collectorapi.Snapshot {
	snapshot := collectorapi.Snapshot{CollectedAt: time.Now().UTC()}

	configPath := strings.TrimSpace(os.Getenv("NGINX_CONF_PATH"))
	if configPath == "" {
		configPath = "/etc/nginx/nginx.conf"
	}
	pidPath := strings.TrimSpace(os.Getenv("NGINX_PID_PATH"))
	if pidPath == "" {
		pidPath = "/run/nginx/nginx.pid"
	}
	stubURL := strings.TrimSpace(os.Getenv("NGINX_STUB_STATUS_URL"))
	if stubURL == "" {
		stubURL = defaultStubURL
	}

	snapshot.Nginx.ConfigPath = configPath
	snapshot.Nginx.PIDPath = pidPath
	snapshot.Nginx.CPUNum = runtime.NumCPU()

	if content, err := os.ReadFile(configPath); err == nil {
		snapshot.Config = collectorapi.Config{Path: configPath, Content: string(content)}
	}

	if pid := readPID(pidPath); pid > 0 {
		snapshot.Nginx.PID = pid
		snapshot.Nginx.Running = processAlive(pid)
	}

	snapshot.StubStatus = collectStub(stubURL)
	snapshot.Processes = collectProcesses()
	snapshot.Server = collectServer()
	snapshot.Targets = probeTargets(request.Targets)
	return snapshot
}

func readPID(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	item, err := process.NewProcess(int32(pid))
	if err != nil {
		return false
	}
	running, err := item.IsRunning()
	return err == nil && running
}

func collectStub(url string) collectorapi.StubStatus {
	result := collectorapi.StubStatus{URL: url}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.Raw = string(body)
	result.Enabled = resp.StatusCode == http.StatusOK && strings.Contains(result.Raw, "Active connections:")
	return result
}

func collectProcesses() []collectorapi.Process {
	processes, err := process.Processes()
	if err != nil {
		return nil
	}
	result := make([]collectorapi.Process, 0, len(processes))
	for _, item := range processes {
		name, nameErr := item.Name()
		if nameErr != nil || strings.TrimSuffix(strings.ToLower(name), ".exe") != "nginx" {
			continue
		}
		entry := collectorapi.Process{PID: int(item.Pid), Name: name}
		if cmdline, cmdErr := item.Cmdline(); cmdErr == nil {
			entry.Cmdline = cmdline
		}
		if ppid, ppidErr := item.Ppid(); ppidErr == nil {
			entry.PPID = int(ppid)
		}
		if mem, memErr := item.MemoryInfo(); memErr == nil && mem != nil {
			entry.RSSBytes = mem.RSS
		}
		if times, timeErr := item.Times(); timeErr == nil && times != nil {
			entry.CPUUserSeconds = times.User
			entry.CPUSystemSecs = times.System
		}
		result = append(result, entry)
	}
	return result
}

func collectServer() collectorapi.Server {
	result := collectorapi.Server{CPUNum: runtime.NumCPU()}
	if info, err := host.Info(); err == nil {
		result.Hostname = info.Hostname
		result.OS = info.OS
		result.Platform = info.Platform
		result.PlatformFamily = info.PlatformFamily
		result.PlatformVersion = info.PlatformVersion
		result.KernelVersion = info.KernelVersion
		result.KernelArch = info.KernelArch
		result.VirtualizationSystem = info.VirtualizationSystem
		result.VirtualizationRole = info.VirtualizationRole
		result.Uptime = info.Uptime
	}
	if infos, err := cpu.Info(); err == nil && len(infos) > 0 {
		result.CPUModel = infos[0].ModelName
		result.CPUMHz = infos[0].Mhz
		result.CPUCores = int(infos[0].Cores)
	}
	if before, err := cpu.Times(false); err == nil && len(before) > 0 {
		time.Sleep(250 * time.Millisecond)
		if after, err := cpu.Times(false); err == nil && len(after) > 0 {
			result.CPUUserPercent, result.CPUPercent, result.CPUSystemPercent, result.CPUIdlePercent = cpuUsage(before[0], after[0])
		}
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		result.MemoryTotal = humanBytes(vm.Total)
		result.MemoryUsed = humanBytes(vm.Used)
		result.MemoryFree = humanBytes(vm.Free)
		result.MemoryCached = humanBytes(vm.Cached)
		result.MemoryPercent = round2(vm.UsedPercent)
		result.SwapTotal = humanBytes(vm.SwapTotal)
		result.SwapUsed = humanBytes(vm.SwapTotal - vm.SwapFree)
		result.SwapCached = humanBytes(vm.SwapCached)
		if vm.SwapTotal > 0 {
			result.SwapPercent = round2(float64(vm.SwapTotal-vm.SwapFree) / float64(vm.SwapTotal) * 100)
		}
	}
	if usage, err := disk.Usage("/"); err == nil {
		result.DiskTotal = humanBytes(usage.Total)
		result.DiskUsed = humanBytes(usage.Used)
		result.DiskFree = humanBytes(usage.Free)
		result.DiskPercent = round2(usage.UsedPercent)
	}
	if average, err := load.Avg(); err == nil {
		result.Load1 = round2(average.Load1)
		result.Load5 = round2(average.Load5)
		result.Load15 = round2(average.Load15)
	}
	if counters, err := gnet.IOCounters(true); err == nil {
		for _, item := range counters {
			if item.Name == "lo" || strings.HasPrefix(item.Name, "lo") {
				continue
			}
			result.NetworkRecvBytes += item.BytesRecv
			result.NetworkSentBytes += item.BytesSent
		}
	}
	if counters, err := disk.IOCounters(); err == nil {
		for _, item := range counters {
			result.DiskReadOps += item.ReadCount
			result.DiskWriteOps += item.WriteCount
		}
	}
	result.IPAddresses = ipAddresses()
	return result
}

func cpuUsage(before, after cpu.TimesStat) (user, total, system, idle float64) {
	elapsed := after.Total() - before.Total()
	if elapsed <= 0 {
		return 0, 0, 0, 100
	}
	busy := (after.Total() - after.Idle - after.Iowait) - (before.Total() - before.Idle - before.Iowait)
	if busy < 0 {
		busy = 0
	}
	user = math.Max(0, math.Min(100, (after.User-before.User)/elapsed*100))
	total = math.Max(0, math.Min(100, busy/elapsed*100))
	system = math.Max(0, total-user)
	idle = math.Max(0, 100-total)
	return round2(user), round2(total), round2(system), round2(idle)
}

func ipAddresses() []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	result := make([]string, 0)
	for _, item := range interfaces {
		if item.Flags&net.FlagUp == 0 || item.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := item.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err != nil || ip.IsLoopback() {
				continue
			}
			result = append(result, ip.String())
		}
	}
	return result
}

func humanBytes(bytes uint64) string {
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

func round2(value float64) float64 {
	return math.Round(value*100) / 100
}

func probeTargets(targets []collectorapi.Target) []collectorapi.TargetResult {
	if len(targets) == 0 {
		return nil
	}
	results := make([]collectorapi.TargetResult, len(targets))
	sem := make(chan struct{}, 10)
	done := make(chan struct{}, len(targets))
	for index, target := range targets {
		go func(index int, target collectorapi.Target) {
			sem <- struct{}{}
			defer func() { <-sem; done <- struct{}{} }()
			results[index] = probeTarget(target)
		}(index, target)
	}
	for range targets {
		<-done
	}
	return results
}

func probeTarget(target collectorapi.Target) collectorapi.TargetResult {
	result := collectorapi.TargetResult{Key: target.Key}
	if target.Host == "" || target.Port == "" {
		result.Error = "target host or port is empty"
		return result
	}
	address := net.JoinHostPort(target.Host, target.Port)
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	start := time.Now()
	var conn net.Conn
	var err error
	if target.Scheme == "https" || target.Scheme == "grpcs" {
		conn, err = tls.DialWithDialer(dialer, "tcp", address, &tls.Config{InsecureSkipVerify: true})
	} else {
		conn, err = dialer.Dial("tcp", address)
	}
	latency := float32(time.Since(start).Microseconds()) / 1000
	if err != nil {
		result.Error = err.Error()
		return result
	}
	_ = conn.Close()
	result.Online = true
	result.LatencyMs = latency
	return result
}
