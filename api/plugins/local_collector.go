package plugins

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
)

// RunLocalCollector executes the performance collector module for the local
// node and decodes its raw snapshot. Parsing and aggregation stay in the core.
func RunLocalCollector(ctx context.Context) (*collectorapi.Snapshot, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if err := ensureLocalModule(ctx, collectorapi.ModuleName); err != nil {
		return nil, err
	}
	response, err := h.Collect(ctx, collectorapi.ModuleName, agentapi.ModuleCollectRequest{Name: collectorapi.ModuleName})
	if err != nil {
		return nil, err
	}
	var snapshot collectorapi.Snapshot
	if err := json.Unmarshal(response.Data, &snapshot); err != nil {
		return nil, fmt.Errorf("decode collector snapshot: %w", err)
	}
	if snapshot.CollectedAt.IsZero() {
		snapshot.CollectedAt = response.CollectedAt
	}
	return &snapshot, nil
}
