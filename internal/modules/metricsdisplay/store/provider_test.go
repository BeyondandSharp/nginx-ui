package metricsstore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

func newTestClient(t *testing.T) storageapi.Store {
	t.Helper()
	// A collector snapshot keeps the payload builders off the host sampler, so
	// the test does not wait a second per frame.
	performance.SetSnapshotProvider(func(context.Context) (*collectorapi.Snapshot, error) {
		return &collectorapi.Snapshot{
			CollectedAt: time.Now(),
			Server: collectorapi.Server{
				Hostname: "metrics-store-test", CPUNum: 2,
				MemoryTotal: "8 GiB", DiskTotal: "64 GiB",
			},
		}, nil
	})
	t.Cleanup(func() { performance.SetSnapshotProvider(nil) })

	broker := storage.NewBroker()
	if err := broker.Register(NewProvider()); err != nil {
		t.Fatalf("register provider: %v", err)
	}
	client, err := broker.Client("metrics-display", []storageapi.Collection{
		moduleapi.AnalyticsCollection, moduleapi.NodesCollection,
	})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return client
}

func TestProviderRendersReadOnlyPayloads(t *testing.T) {
	client := newTestClient(t)
	tests := []struct {
		collection storageapi.Collection
		id         string
		keys       []string
	}{
		{moduleapi.AnalyticsCollection, moduleapi.HTTPInitRecord,
			[]string{"host", "ip_addresses", "cpu", "network", "disk_io", "memory", "disk", "loadavg"}},
		{moduleapi.AnalyticsCollection, moduleapi.WSStatRecord,
			[]string{"sampled_at", "uptime", "loadavg", "cpu", "memory", "disk", "network"}},
		{moduleapi.AnalyticsCollection, moduleapi.WSIntroStatRecord,
			[]string{"avg_load", "cpu_percent", "memory_percent", "disk_percent", "network", "status", "response_at", "upstream_status_map"}},
		{moduleapi.AnalyticsCollection, moduleapi.WSIntroInfoRecord,
			[]string{"node_runtime_info", "version", "cpu_num", "memory_total", "disk_total", "avg_load", "cpu_percent"}},
		{moduleapi.NodesCollection, moduleapi.NodesSnapshotRecord, nil},
	}
	for _, test := range tests {
		record, err := client.Get(context.Background(), test.collection, test.id)
		if err != nil {
			t.Fatalf("get %s/%s: %v", test.collection, test.id, err)
		}
		if record.ID != test.id || record.Collection != test.collection || record.Version != 1 {
			t.Fatalf("unexpected record %+v", record)
		}
		var payload map[string]any
		if err := json.Unmarshal(record.Data, &payload); err != nil {
			t.Fatalf("decode %s/%s: %v", test.collection, test.id, err)
		}
		for _, key := range test.keys {
			if _, ok := payload[key]; !ok {
				t.Fatalf("%s/%s is missing %q: %s", test.collection, test.id, key, record.Data)
			}
		}
	}
}

func TestProviderRejectsWritesAndUnknownRecords(t *testing.T) {
	client := newTestClient(t)
	if err := client.Delete(context.Background(), moduleapi.AnalyticsCollection, moduleapi.WSStatRecord, nil); err == nil {
		t.Fatal("the analytics collection must be read-only")
	} else {
		var storageErr *storageapi.Error
		if !errors.As(err, &storageErr) || storageErr.Code != storageapi.CodeUnsupported {
			t.Fatalf("unexpected error %v", err)
		}
	}
	_, err := client.Get(context.Background(), moduleapi.AnalyticsCollection, "unknown")
	if err == nil {
		t.Fatal("an unknown record must fail")
	}
	var storageErr *storageapi.Error
	if !errors.As(err, &storageErr) || storageErr.Code != storageapi.CodeUnavailable {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestProviderRequiresAGrant(t *testing.T) {
	broker := storage.NewBroker()
	if err := broker.Register(NewProvider()); err != nil {
		t.Fatal(err)
	}
	client, err := broker.Client("other-module", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Get(context.Background(), moduleapi.AnalyticsCollection, moduleapi.WSStatRecord)
	var storageErr *storageapi.Error
	if !errors.As(err, &storageErr) || storageErr.Code != storageapi.CodeDenied {
		t.Fatalf("a module without a grant must be denied, got %v", err)
	}
}

func TestBootstrapRegistersTheProvider(t *testing.T) {
	if err := Bootstrap(); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if err := Bootstrap(); err != nil {
		t.Fatalf("bootstrap must be idempotent: %v", err)
	}
	snapshot := storage.DefaultBroker().Snapshot()
	found := false
	for _, collection := range snapshot.Collections {
		if collection.Collection == moduleapi.AnalyticsCollection {
			found = true
			if len(collection.Operations) != 1 || collection.Operations[0] != storageapi.OpGet {
				t.Fatalf("the analytics collection must be read-only: %v", collection.Operations)
			}
		}
	}
	if !found {
		t.Fatal("bootstrap did not register the analytics collection")
	}
}
