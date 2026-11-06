package performance

import (
	"context"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
)

// BuildFromSnapshot turns a raw collector snapshot into the response shape the
// existing dashboard already consumes. CPU percentages need two snapshots and
// are computed here, never in the module.
func BuildFromSnapshot(snapshot *collectorapi.Snapshot, previous *collectorapi.Snapshot) NginxPerformanceResponse {
	if snapshot == nil {
		return NginxPerformanceResponse{Running: false, Error: "collector returned no snapshot"}
	}
	if !snapshot.Nginx.Running {
		return NginxPerformanceResponse{Running: false}
	}

	stub := ParseStubStatus(snapshot.StubStatus.Raw)
	processInfo := buildProcessInfo(snapshot, previous)
	configInfo, err := parseNginxConfigContent(snapshot.Config.Content)
	if err != nil {
		return NginxPerformanceResponse{
			Running: true, StubStatusEnabled: snapshot.StubStatus.Enabled,
			Error: err.Error(),
		}
	}
	response := NginxPerformanceResponse{
		Running:           true,
		StubStatusEnabled: snapshot.StubStatus.Enabled,
		Info: NginxPerformanceInfo{
			StubStatusData:   stub,
			NginxProcessInfo: processInfo,
			NginxConfigInfo:  *configInfo,
		},
	}
	if !snapshot.StubStatus.Enabled && snapshot.StubStatus.Error != "" {
		response.Error = snapshot.StubStatus.Error
	}
	return response
}

// ParseStubStatus parses the nginx stub_status plain-text response.
func ParseStubStatus(raw string) StubStatusData {
	result := StubStatusData{}
	if m := regexp.MustCompile(`Active connections:\s+(\d+)`).FindStringSubmatch(raw); len(m) > 1 {
		result.Active, _ = strconv.Atoi(m[1])
	}
	if m := regexp.MustCompile(`(\d+)\s+(\d+)\s+(\d+)`).FindStringSubmatch(raw); len(m) > 3 {
		result.Accepts, _ = strconv.Atoi(m[1])
		result.Handled, _ = strconv.Atoi(m[2])
		result.Requests, _ = strconv.Atoi(m[3])
	}
	if m := regexp.MustCompile(`Reading:\s+(\d+)\s+Writing:\s+(\d+)\s+Waiting:\s+(\d+)`).FindStringSubmatch(raw); len(m) > 3 {
		result.Reading, _ = strconv.Atoi(m[1])
		result.Writing, _ = strconv.Atoi(m[2])
		result.Waiting, _ = strconv.Atoi(m[3])
	}
	return result
}

func buildProcessInfo(snapshot, previous *collectorapi.Snapshot) NginxProcessInfo {
	result := NginxProcessInfo{}
	cpuNum := snapshot.Nginx.CPUNum
	if cpuNum <= 0 {
		cpuNum = runtime.NumCPU()
	}
	previousCPU := make(map[int]float64)
	if previous != nil {
		for _, item := range previous.Processes {
			previousCPU[item.PID] = item.CPUUserSeconds + item.CPUSystemSecs
		}
	}
	elapsed := 0.0
	if previous != nil && !previous.CollectedAt.IsZero() && !snapshot.CollectedAt.IsZero() {
		elapsed = snapshot.CollectedAt.Sub(previous.CollectedAt).Seconds()
	}
	totalMemory := 0.0
	totalCPU := 0.0
	for _, item := range snapshot.Processes {
		result.Other++ // corrected by the specific classifications below
		if item.PID == snapshot.Nginx.PID || strings.Contains(item.Cmdline, "nginx: master process") {
			result.Master++
		} else if strings.Contains(item.Cmdline, "worker process") {
			result.Workers++
		} else if strings.Contains(item.Cmdline, "cache") {
			result.Cache++
		}
		totalMemory += float64(item.RSSBytes) / 1024 / 1024
		if elapsed > 0 {
			current := item.CPUUserSeconds + item.CPUSystemSecs
			if before, ok := previousCPU[item.PID]; ok && current >= before {
				totalCPU += (current - before) / elapsed * 100 / float64(cpuNum)
			}
		}
	}
	result.Other -= result.Workers + result.Master + result.Cache
	if result.Other < 0 {
		result.Other = 0
	}
	result.CPUUsage = math.Round(totalCPU)
	result.MemoryUsage = math.Round(totalMemory*100) / 100
	return result
}

// RuntimeSampler keeps the previous raw snapshot per node so CPU deltas and
// process CPU are computed in the controller.
type RuntimeSampler struct {
	mu        sync.Mutex
	snapshots map[uint64]*collectorapi.Snapshot
}

func NewRuntimeSampler() *RuntimeSampler {
	return &RuntimeSampler{snapshots: make(map[uint64]*collectorapi.Snapshot)}
}

// Build records snapshot as the latest observation for nodeID and returns the
// response shape the dashboard consumes.
func (s *RuntimeSampler) Build(nodeID uint64, snapshot *collectorapi.Snapshot) NginxPerformanceResponse {
	s.mu.Lock()
	previous := s.snapshots[nodeID]
	s.snapshots[nodeID] = snapshot
	s.mu.Unlock()
	return BuildFromSnapshot(snapshot, previous)
}

func (s *RuntimeSampler) Collect(ctx context.Context, nodeID uint64, client *agentclient.Client) (NginxPerformanceResponse, error) {
	snapshot, err := agentmodules.Collect(ctx, client)
	if err != nil {
		return NginxPerformanceResponse{}, err
	}
	s.mu.Lock()
	previous := s.snapshots[nodeID]
	s.snapshots[nodeID] = snapshot
	s.mu.Unlock()
	return BuildFromSnapshot(snapshot, previous), nil
}

func (s *RuntimeSampler) Reset(nodeID uint64) {
	s.mu.Lock()
	delete(s.snapshots, nodeID)
	s.mu.Unlock()
}
