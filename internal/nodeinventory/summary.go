// Package nodeinventory scans the local inventory of runtime nodes for drift.
package nodeinventory

import (
	"context"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
)

// Summary reports how much of a runtime node's local inventory is unmanaged or
// drifted.
type Summary struct {
	ID        uint64 `json:"id"`
	Name      string `json:"name"`
	Total     int    `json:"total"`
	Unmanaged int    `json:"unmanaged"`
	Drifted   int    `json:"drifted"`
	Error     string `json:"error,omitempty"`
}

var cache = struct {
	sync.RWMutex
	updated time.Time
	nodes   []Summary
}{}

const cacheTTL = 2 * time.Minute

// Scan reads the local inventory of every enabled runtime node. It is
// read-only and best-effort per node, and refreshes the cache.
func Scan(ctx context.Context) []Summary {
	result := make([]Summary, 0)
	db := model.UseDB()
	if db != nil {
		var nodes []*model.Node
		if err := db.Where("kind = ? AND enabled = ?", model.NodeKindRuntime, true).Find(&nodes).Error; err != nil {
			return result
		}
		for _, node := range nodes {
			summary := Summary{ID: node.ID, Name: node.Name}
			client, err := agentclient.New(node)
			if err == nil {
				var inventory *agentapi.Inventory
				inventory, err = client.Inventory(ctx)
				if err == nil && inventory != nil {
					for _, entry := range inventory.Entries {
						summary.Total++
						if !entry.Managed {
							summary.Unmanaged++
						}
						if entry.Drifted {
							summary.Drifted++
						}
					}
				}
			}
			if err != nil {
				summary.Error = err.Error()
			}
			result = append(result, summary)
		}
	}
	cache.Lock()
	cache.updated = time.Now()
	cache.nodes = result
	cache.Unlock()
	return result
}

// Cached returns the cached summary when it is still fresh.
func Cached() ([]Summary, time.Time, bool) {
	cache.RLock()
	defer cache.RUnlock()
	if cache.updated.IsZero() || time.Since(cache.updated) >= cacheTTL {
		return nil, cache.updated, false
	}
	return cache.nodes, cache.updated, true
}
