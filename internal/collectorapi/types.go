// Package collectorapi defines the raw snapshot contract shared by the
// controller and the optional nginx performance collector module. The module
// only reads local facts; all parsing, aggregation, history and presentation
// stay in the controller.
package collectorapi

import "time"

const (
	ModuleName = "nginx-performance"
	APIVersion = "collect.v1"
	Entry      = "collector"
)

// Snapshot is the raw, unprocessed observation returned by the collector.
type Snapshot struct {
	CollectedAt time.Time      `json:"collected_at"`
	Nginx       Nginx          `json:"nginx"`
	StubStatus  StubStatus     `json:"stub_status"`
	Processes   []Process      `json:"processes"`
	Config      Config         `json:"config"`
	Server      Server         `json:"server"`
	Targets     []TargetResult `json:"targets,omitempty"`
}

// Nginx describes the local nginx process.
type Nginx struct {
	Running    bool   `json:"running"`
	PID        int    `json:"pid,omitempty"`
	Version    string `json:"version,omitempty"`
	CPUNum     int    `json:"cpu_num,omitempty"`
	ConfigPath string `json:"config_path,omitempty"`
	PIDPath    string `json:"pid_path,omitempty"`
}

// StubStatus carries the raw response from the local stub_status endpoint.
type StubStatus struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url,omitempty"`
	Raw     string `json:"raw,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Process is one local nginx process. Classification and CPU percentages are
// computed by the controller.
type Process struct {
	PID            int     `json:"pid"`
	PPID           int     `json:"ppid"`
	Name           string  `json:"name,omitempty"`
	Cmdline        string  `json:"cmdline,omitempty"`
	RSSBytes       uint64  `json:"rss_bytes,omitempty"`
	CPUUserSeconds float64 `json:"cpu_user_seconds,omitempty"`
	CPUSystemSecs  float64 `json:"cpu_system_seconds,omitempty"`
}

// Config carries the main nginx.conf content. The controller parses it.
type Config struct {
	Path    string `json:"path,omitempty"`
	Content string `json:"content,omitempty"`
}

// CollectRequest is sent to the module on stdin.
type CollectRequest struct {
	Include []string `json:"include,omitempty"`
	Targets []Target `json:"targets,omitempty"`
}

// Target is one proxy target the module should test from the node's network.
type Target struct {
	Key    string `json:"key"`
	Host   string `json:"host"`
	Port   string `json:"port"`
	Scheme string `json:"scheme,omitempty"`
}

// TargetResult is the module's reachability result for one target.
type TargetResult struct {
	Key       string  `json:"key"`
	Online    bool    `json:"online"`
	LatencyMs float32 `json:"latency_ms"`
	Error     string  `json:"error,omitempty"`
}

// Server contains the host facts the server dashboard needs. The collector
// module gathers them so the base agent stays minimal.
type Server struct {
	Hostname             string   `json:"hostname,omitempty"`
	OS                   string   `json:"os,omitempty"`
	Platform             string   `json:"platform,omitempty"`
	PlatformFamily       string   `json:"platform_family,omitempty"`
	PlatformVersion      string   `json:"platform_version,omitempty"`
	KernelVersion        string   `json:"kernel_version,omitempty"`
	KernelArch           string   `json:"kernel_arch,omitempty"`
	VirtualizationSystem string   `json:"virtualization_system,omitempty"`
	VirtualizationRole   string   `json:"virtualization_role,omitempty"`
	Uptime               uint64   `json:"uptime,omitempty"`
	CPUNum               int      `json:"cpu_num,omitempty"`
	CPUCores             int      `json:"cpu_cores,omitempty"`
	CPUModel             string   `json:"cpu_model,omitempty"`
	CPUMHz               float64  `json:"cpu_mhz,omitempty"`
	CPUUserPercent       float64  `json:"cpu_user_percent,omitempty"`
	CPUSystemPercent     float64  `json:"cpu_system_percent,omitempty"`
	CPUIdlePercent       float64  `json:"cpu_idle_percent,omitempty"`
	CPUPercent           float64  `json:"cpu_percent,omitempty"`
	MemoryTotal          string   `json:"memory_total,omitempty"`
	MemoryUsed           string   `json:"memory_used,omitempty"`
	MemoryFree           string   `json:"memory_free,omitempty"`
	MemoryCached         string   `json:"memory_cached,omitempty"`
	MemoryPercent        float64  `json:"memory_percent,omitempty"`
	SwapTotal            string   `json:"swap_total,omitempty"`
	SwapUsed             string   `json:"swap_used,omitempty"`
	SwapCached           string   `json:"swap_cached,omitempty"`
	SwapPercent          float64  `json:"swap_percent,omitempty"`
	DiskTotal            string   `json:"disk_total,omitempty"`
	DiskUsed             string   `json:"disk_used,omitempty"`
	DiskFree             string   `json:"disk_free,omitempty"`
	DiskPercent          float64  `json:"disk_percent,omitempty"`
	Load1                float64  `json:"load1,omitempty"`
	Load5                float64  `json:"load5,omitempty"`
	Load15               float64  `json:"load15,omitempty"`
	NetworkRecvBytes     uint64   `json:"network_recv_bytes,omitempty"`
	NetworkSentBytes     uint64   `json:"network_sent_bytes,omitempty"`
	DiskReadOps          uint64   `json:"disk_read_ops,omitempty"`
	DiskWriteOps         uint64   `json:"disk_write_ops,omitempty"`
	IPAddresses          []string `json:"ip_addresses,omitempty"`
}
