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

func TestGetAnalyticInitUsesCollectorSnapshot(t *testing.T) {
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

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/analytic/intro", nil)

	GetAnalyticInit(context)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Host struct {
			Hostname string `json:"hostname"`
		} `json:"host"`
		CPU struct {
			Info []struct {
				ModelName string `json:"modelName"`
			} `json:"info"`
		} `json:"cpu"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Host.Hostname != "node-a" {
		t.Fatalf("unexpected host %q", payload.Host.Hostname)
	}
	if len(payload.CPU.Info) != 4 || payload.CPU.Info[0].ModelName != "Test CPU" {
		t.Fatalf("unexpected cpu info %+v", payload.CPU.Info)
	}
}
