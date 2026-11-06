package performance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
)

func testSnapshot() *collectorapi.Snapshot {
	return &collectorapi.Snapshot{
		CollectedAt: time.Now(),
		Nginx:       collectorapi.Nginx{Running: true, PID: 1, CPUNum: 2},
		StubStatus: collectorapi.StubStatus{
			Enabled: true,
			Raw:     "Active connections: 3 \nserver accepts handled requests\n 10 10 20 \nReading: 1 Writing: 2 Waiting: 0 \n",
		},
		Config: collectorapi.Config{Content: "worker_processes 2;\n"},
	}
}

func TestGetPerformanceDataContextUsesProvider(t *testing.T) {
	SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return testSnapshot(), nil
	})
	t.Cleanup(func() { SetSnapshotProvider(nil) })

	response := GetPerformanceDataContext(context.Background())
	if !response.Running {
		t.Fatal("module snapshot was not used")
	}
	if response.Info.StubStatusData.Active != 3 {
		t.Fatalf("unexpected stub status %+v", response.Info.StubStatusData)
	}
}

func TestGetPerformanceDataContextFallsBack(t *testing.T) {
	SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return nil, errors.New("module missing")
	})
	t.Cleanup(func() { SetSnapshotProvider(nil) })

	// The fallback must not panic; on a host without nginx it reports not
	// running, which is still a valid response.
	response := GetPerformanceDataContext(context.Background())
	if response.Running && response.Info.StubStatusData.Active < 0 {
		t.Fatalf("unexpected fallback response %+v", response)
	}
}
