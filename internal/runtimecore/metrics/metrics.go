// Package metrics samples host resource usage without the controller's
// analytics/database stack.
package metrics

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
)

// DefaultInterval is the CPU sampling window. A short window keeps a status
// request responsive while still producing a meaningful percentage.
const DefaultInterval = 250 * time.Millisecond

// Sample is one point-in-time host measurement.
type Sample struct {
	CPUPercent    float64
	MemoryPercent float64
	DiskPercent   float64
	Load1         float64
	Load5         float64
	Load15        float64
	Uptime        uint64
	CPUNum        int
	MemoryTotal   string
	DiskTotal     string
}

// Collector samples host metrics.
type Collector struct {
	interval time.Duration
	diskPath string
}

// New creates a collector. A non-positive interval uses DefaultInterval.
func New(interval time.Duration) *Collector {
	if interval <= 0 {
		interval = DefaultInterval
	}
	return &Collector{interval: interval, diskPath: rootPath()}
}

// Sample returns the current measurements. Individual providers that are
// unavailable on the host (for example load average on Windows) leave their
// field at zero instead of failing the whole sample. Context cancellation is
// returned as an error.
func (c *Collector) Sample(ctx context.Context) (Sample, error) {
	if err := ctx.Err(); err != nil {
		return Sample{}, err
	}
	sample := Sample{CPUNum: runtime.NumCPU()}

	if percents, err := cpu.PercentWithContext(ctx, c.interval, false); err == nil && len(percents) > 0 {
		sample.CPUPercent = round2(percents[0])
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		sample.MemoryPercent = round2(vm.UsedPercent)
		sample.MemoryTotal = humanBytes(vm.Total)
	}
	if usage, err := disk.UsageWithContext(ctx, c.diskPath); err == nil {
		sample.DiskPercent = round2(usage.UsedPercent)
		sample.DiskTotal = humanBytes(usage.Total)
	}
	if average, err := load.AvgWithContext(ctx); err == nil {
		sample.Load1 = round2(average.Load1)
		sample.Load5 = round2(average.Load5)
		sample.Load15 = round2(average.Load15)
	}
	if uptime, err := host.UptimeWithContext(ctx); err == nil {
		sample.Uptime = uptime
	}
	return sample, ctx.Err()
}

func rootPath() string {
	if runtime.GOOS != "windows" {
		return "/"
	}
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return filepath.Clean(drive + `\`)
}

func round2(value float64) float64 {
	return float64(int(value*100+0.5)) / 100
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
