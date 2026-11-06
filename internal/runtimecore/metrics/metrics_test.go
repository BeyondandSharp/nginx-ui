package metrics

import (
	"context"
	"testing"
	"time"
)

func TestSample(t *testing.T) {
	collector := New(10 * time.Millisecond)
	sample, err := collector.Sample(context.Background())
	if err != nil {
		t.Fatalf("sample: %v", err)
	}
	if sample.CPUNum <= 0 {
		t.Fatalf("cpu num = %d", sample.CPUNum)
	}
	if sample.CPUPercent < 0 || sample.CPUPercent > 100 {
		t.Fatalf("cpu percent = %v", sample.CPUPercent)
	}
	if sample.MemoryPercent < 0 || sample.MemoryPercent > 100 {
		t.Fatalf("memory percent = %v", sample.MemoryPercent)
	}
	if sample.MemoryTotal == "" {
		t.Fatal("memory total is empty")
	}
}

func TestSampleHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(time.Second).Sample(ctx); err == nil {
		t.Fatal("cancelled sample did not return an error")
	}
}
