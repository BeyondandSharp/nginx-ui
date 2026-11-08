package analytic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/gin-gonic/gin"
)

func TestInitPayloadUsesCollectorSnapshot(t *testing.T) {
	performance.SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return &collectorapi.Snapshot{
			CollectedAt: time.Now(),
			Server: collectorapi.Server{
				Hostname: "node-a", Platform: "ubuntu", CPUNum: 4,
				CPUModel: "Test CPU", MemoryTotal: "16 GiB", DiskTotal: "100 GiB",
			},
		}, nil
	})
	t.Cleanup(func() { performance.SetSnapshotProvider(nil) })

	payload := InitPayload(context.Background())

	if payload.Host.Hostname != "node-a" {
		t.Fatalf("unexpected host %q", payload.Host.Hostname)
	}
	if len(payload.CPU.Info) != 4 || payload.CPU.Info[0].ModelName != "Test CPU" {
		t.Fatalf("unexpected cpu info %+v", payload.CPU.Info)
	}
}

func TestGetNodeUsesCollectorSnapshot(t *testing.T) {
	performance.SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return &collectorapi.Snapshot{
			CollectedAt: time.Now(),
			Server: collectorapi.Server{
				CPUNum: 8, MemoryTotal: "32 GiB", DiskTotal: "512 GiB",
			},
		}, nil
	})
	t.Cleanup(func() { performance.SetSnapshotProvider(nil) })

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/node", nil)

	GetNode(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		CPUNum      int    `json:"cpu_num"`
		MemoryTotal string `json:"memory_total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.CPUNum != 8 || payload.MemoryTotal != "32 GiB" {
		t.Fatalf("unexpected node info %+v", payload)
	}
}

// TestPayloadBuildersKeepTheirWireShapes pins the exported payload builders the
// read-only metrics store renders for the artifact.
func TestPayloadBuildersKeepTheirWireShapes(t *testing.T) {
	performance.SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return &collectorapi.Snapshot{
			CollectedAt: time.Now(),
			Server: collectorapi.Server{
				Hostname: "node-b", CPUNum: 2, MemoryTotal: "8 GiB", DiskTotal: "64 GiB",
			},
		}, nil
	})
	t.Cleanup(func() { performance.SetSnapshotProvider(nil) })

	stat, err := StatPayload(context.Background())
	if err != nil {
		t.Fatalf("stat payload: %v", err)
	}
	raw, err := json.Marshal(stat)
	if err != nil {
		t.Fatal(err)
	}
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sampled_at", "uptime", "loadavg", "cpu", "memory", "disk", "network"} {
		if _, ok := frame[key]; !ok {
			t.Fatalf("stat frame is missing %q: %s", key, raw)
		}
	}

	raw, err = json.Marshal(NodeIntroPayload(true))
	if err != nil {
		t.Fatal(err)
	}
	var intro map[string]any
	if err := json.Unmarshal(raw, &intro); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"node_runtime_info", "version", "cpu_num", "memory_total", "disk_total", "avg_load", "cpu_percent"} {
		if _, ok := intro[key]; !ok {
			t.Fatalf("intro frame is missing %q: %s", key, raw)
		}
	}

	raw, err = json.Marshal(NodesSnapshotPayload())
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("empty node map should marshal to {}: %s", raw)
	}
}
