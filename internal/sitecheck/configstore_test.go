package sitecheck

import (
	"context"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// TestMain makes the controller-table store the package default, so the older
// tests keep their historical DB-backed behavior without a node module host.
// Individual tests replace it with a node-backed fake to cover the production
// path.
func TestMain(m *testing.M) {
	restore := setSiteConfigStore(newDBSiteConfigStore())
	code := m.Run()
	restore()
	os.Exit(code)
}

// fakeSiteConfigStore is an in-memory SiteConfigStore. nodeBacked selects
// whether the package treats it as the node-owned store; the same value can act
// as the controller-table store for the legacy-path tests.
type fakeSiteConfigStore struct {
	mu sync.Mutex

	nodeBacked bool
	configs    []*model.SiteConfig
	nextID     uint64
	siteIndex  uint64

	saveCalls    int
	listCalls    int
	updateCalls  int
	deleteCalls  int
	resolveCalls int
}

func newFakeSiteConfigStore(nodeBacked bool) *fakeSiteConfigStore {
	return &fakeSiteConfigStore{nodeBacked: nodeBacked, nextID: 100}
}

// IsNodeStore reports whether the store is node-backed.
func (f *fakeSiteConfigStore) IsNodeStore() bool {
	return f.nodeBacked
}

// List returns copies of every stored config ordered by id.
func (f *fakeSiteConfigStore) List(_ context.Context) ([]*model.SiteConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	configs := make([]*model.SiteConfig, 0, len(f.configs))
	for _, config := range f.configs {
		copied := *config
		configs = append(configs, &copied)
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].ID < configs[j].ID })
	return configs, nil
}

// Save creates or updates one config and returns a copy of the stored row.
func (f *fakeSiteConfigStore) Save(_ context.Context, config *model.SiteConfig) (*model.SiteConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalls++
	for _, stored := range f.configs {
		if config.ID != 0 && stored.ID == config.ID {
			updated := *config
			updated.Model = stored.Model
			*stored = updated
			copied := *stored
			return &copied, nil
		}
		if config.SiteKey != "" && stored.SiteKey == config.SiteKey {
			updated := *config
			updated.Model = stored.Model
			*stored = updated
			copied := *stored
			return &copied, nil
		}
	}
	record := *config
	record.Model = model.Model{ID: f.nextID, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	f.nextID++
	f.configs = append(f.configs, &record)
	copied := record
	return &copied, nil
}

// UpdateFields patches the given columns of one config.
func (f *fakeSiteConfigStore) UpdateFields(_ context.Context, id uint64, fields map[string]any) (*model.SiteConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	for _, stored := range f.configs {
		if stored.ID != id {
			continue
		}
		applySiteConfigFields(stored, fields)
		stored.UpdatedAt = time.Now()
		copied := *stored
		return &copied, nil
	}
	return nil, gorm.ErrRecordNotFound
}

// DeleteByIndexes removes the configs of the given indexes.
func (f *fakeSiteConfigStore) DeleteByIndexes(_ context.Context, indexes []uint64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls++
	wanted := make(map[uint64]struct{}, len(indexes))
	for _, index := range indexes {
		wanted[index] = struct{}{}
	}
	kept := make([]*model.SiteConfig, 0, len(f.configs))
	var deleted int64
	for _, config := range f.configs {
		if _, ok := wanted[config.SiteIndex]; ok {
			deleted++
			continue
		}
		kept = append(kept, config)
	}
	f.configs = kept
	return deleted, nil
}

// DeleteAll removes every config.
func (f *fakeSiteConfigStore) DeleteAll(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls++
	deleted := int64(len(f.configs))
	f.configs = nil
	return deleted, nil
}

// ByIndex returns the configs of one index, newest update first.
func (f *fakeSiteConfigStore) ByIndex(_ context.Context, siteIndex uint64) ([]*model.SiteConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var configs []*model.SiteConfig
	for _, config := range f.configs {
		if config.SiteIndex != siteIndex {
			continue
		}
		copied := *config
		configs = append(configs, &copied)
	}
	sort.Slice(configs, func(i, j int) bool {
		if !configs[i].UpdatedAt.Equal(configs[j].UpdatedAt) {
			return configs[i].UpdatedAt.After(configs[j].UpdatedAt)
		}
		return configs[i].ID > configs[j].ID
	})
	return configs, nil
}

// ResolveSiteIndex returns the configured site row id.
func (f *fakeSiteConfigStore) ResolveSiteIndex(_ context.Context, siteName string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolveCalls++
	return f.siteIndex, nil
}

func (f *fakeSiteConfigStore) calls() (save, update, remove int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saveCalls, f.updateCalls, f.deleteCalls
}
