package main

import (
	"fmt"
	"math"
	"net/http"
	"runtime"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentproto"
)

type memStat struct {
	Total     string
	Used      string
	Free      string
	Cached    string
	SwapUsed  string
	SwapTotal string
	Pressure  float64
}

type diskStat struct {
	Total      string
	Percentage float64
}

type loadStat struct {
	Load1  float64 `json:"load1"`
	Load5  float64 `json:"load5"`
	Load15 float64 `json:"load15"`
}

type netStat struct {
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

// nodeStat mirrors internal/analytic.NodeStat so the controller reads the agent
// stream with the same decoder.
type nodeStat struct {
	AvgLoad           *loadStat      `json:"avg_load"`
	CPUPercent        float64        `json:"cpu_percent"`
	MemoryPercent     float64        `json:"memory_percent"`
	DiskPercent       float64        `json:"disk_percent"`
	Network           netStat        `json:"network"`
	Status            bool           `json:"status"`
	ResponseAt        time.Time      `json:"response_at"`
	UpstreamStatusMap map[string]any `json:"upstream_status_map"`
}

func humanizeIBytes(value uint64) string {
	sizes := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	if value < 10 {
		return fmt.Sprintf("%d B", value)
	}
	exponent := math.Floor(math.Log(float64(value)) / math.Log(1024))
	if int(exponent) >= len(sizes) {
		exponent = float64(len(sizes) - 1)
	}
	suffix := sizes[int(exponent)]
	scaled := math.Floor(float64(value)/math.Pow(1024, exponent)*10+0.5) / 10
	format := "%.0f %s"
	if scaled < 10 {
		format = "%.1f %s"
	}
	return fmt.Sprintf(format, scaled, suffix)
}

func round2(value float64) float64 {
	return math.Round(value*100) / 100
}

func readDiskStat(path string) diskStat {
	if path == "" {
		path = "/"
	}
	total, free, err := filesystemStats(path)
	if err != nil {
		if total, free, err = filesystemStats("/"); err != nil {
			return diskStat{}
		}
	}
	used := uint64(0)
	if total > free {
		used = total - free
	}
	percentage := 0.0
	if total > 0 {
		percentage = round2(float64(used) / float64(total) * 100)
	}
	return diskStat{Total: humanizeIBytes(total), Percentage: percentage}
}

func cpuCount() int {
	if count := runtime.NumCPU(); count > 0 {
		return count
	}
	return 1
}

type cpuTimes struct {
	total float64
	busy  float64
}

// sampleCPUPercent reports the busy CPU share between two samples.
func sampleCPUPercent(interval time.Duration) float64 {
	before, ok := readCPUTimes()
	if !ok {
		return 0
	}
	time.Sleep(interval)
	after, ok := readCPUTimes()
	if !ok {
		return 0
	}
	elapsed := after.total - before.total
	busy := after.busy - before.busy
	if elapsed <= 0 || busy <= 0 {
		return 0
	}
	return round2(math.Min(100, math.Max(0, busy/elapsed*100)))
}

func (s *server) currentNodeStat() nodeStat {
	memory := readMemoryStat()
	disk := readDiskStat(s.nginx.confDir())
	return nodeStat{
		AvgLoad:           readLoad(),
		CPUPercent:        sampleCPUPercent(time.Second),
		MemoryPercent:     memory.Pressure,
		DiskPercent:       disk.Percentage,
		Network:           readNetwork(),
		UpstreamStatusMap: map[string]any{},
	}
}

// handleAnalyticIntro streams the node statistics the controller dashboard
// expects from /api/analytic/intro.
func (s *server) handleAnalyticIntro(w http.ResponseWriter, r *http.Request) {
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

	counter := 0
	const fullInfoInterval = 6
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		var frame any
		if counter%fullInfoInterval == 0 {
			memory := readMemoryStat()
			disk := readDiskStat(s.nginx.confDir())
			stat := s.currentNodeStat()
			frame = map[string]any{
				"node_runtime_info": map[string]any{
					"os":        runtime.GOOS,
					"arch":      runtime.GOARCH,
					"ex_path":   executablePath(),
					"in_docker": inDocker(),
					"cur_version": map[string]any{
						"version":     agentVersion(),
						"build_id":    0,
						"total_build": 0,
						"short_hash":  "",
					},
				},
				"version":             agentVersion(),
				"cpu_num":             cpuCount(),
				"memory_total":        memory.Total,
				"disk_total":          disk.Total,
				"agent_mode":          true,
				"agent_protocol":      agentproto.Protocol,
				"avg_load":            stat.AvgLoad,
				"cpu_percent":         stat.CPUPercent,
				"memory_percent":      stat.MemoryPercent,
				"disk_percent":        stat.DiskPercent,
				"network":             stat.Network,
				"status":              stat.Status,
				"response_at":         stat.ResponseAt,
				"upstream_status_map": stat.UpstreamStatusMap,
			}
		} else {
			frame = s.currentNodeStat()
		}

		if err := conn.WriteJSON(frame); err != nil {
			return
		}
		counter++

		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}
