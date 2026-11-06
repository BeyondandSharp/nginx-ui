package performance

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/uozi-tech/cosy/logger"
)

// SnapshotProvider returns one collector snapshot for the local node. A core
// that can run the performance module installs a provider; a core without the
// module keeps the in-process implementation.
type SnapshotProvider func(ctx context.Context) (*collectorapi.Snapshot, error)

var (
	sourceMu      sync.RWMutex
	source        SnapshotProvider
	sourceSampler = NewRuntimeSampler()
)

// SetSnapshotProvider installs the module-backed collector. Passing nil
// restores the in-process implementation.
func SetSnapshotProvider(provider SnapshotProvider) {
	sourceMu.Lock()
	source = provider
	sourceMu.Unlock()
}

// LocalSnapshot returns one collector snapshot from the module this core hosts.
// It fails when no provider is registered, which lets callers fall back to the
// in-process implementation.
func LocalSnapshot(ctx context.Context) (*collectorapi.Snapshot, error) {
	sourceMu.RLock()
	provider := source
	sourceMu.RUnlock()
	if provider == nil {
		return nil, errors.New("performance module is not available")
	}
	return provider(ctx)
}

// GetPerformanceDataContext prefers the collector module and falls back to the
// in-process implementation. The fallback keeps a source build usable before
// modules are installed.
func GetPerformanceDataContext(ctx context.Context) NginxPerformanceResponse {
	sourceMu.RLock()
	provider := source
	sourceMu.RUnlock()
	if provider == nil {
		return GetPerformanceData()
	}
	collectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	snapshot, err := provider(collectCtx)
	if err != nil {
		logger.Debugf("performance module is unavailable, using the in-process collector: %v", err)
		return GetPerformanceData()
	}
	return sourceSampler.Build(0, snapshot)
}
