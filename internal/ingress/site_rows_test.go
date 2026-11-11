package ingress

import (
	"context"
	"fmt"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/ingresssite"
)

// fakeSiteUpsert is one recorded node upsert.
type fakeSiteUpsert struct {
	path        string
	namespaceID uint64
	managedBy   string
}

// fakeSiteDelete is one recorded node delete.
type fakeSiteDelete struct {
	path      string
	managedBy string
}

// fakeSiteRows stands in for the node-owned site-row client of the apply path.
// It keeps the same contract: upsert by path with an owner assignment, a
// delete only for the matching owner, and a not-found error for a missing row.
type fakeSiteRows struct {
	mu     sync.Mutex
	rows   map[string]ingresssite.Site
	nextID uint64
	upsert []fakeSiteUpsert
	delete []fakeSiteDelete

	upsertErr error
	deleteErr error
	getErr    error
}

func newFakeSiteRows() *fakeSiteRows {
	return &fakeSiteRows{rows: make(map[string]ingresssite.Site)}
}

// setRow installs a row without recording a call, for the state a test starts
// from (e.g. a row the site list backfilled).
func (f *fakeSiteRows) setRow(path, managedBy string, namespaceID uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.rows[path] = ingresssite.Site{ID: f.nextID, Path: path, NamespaceID: namespaceID, ManagedBy: managedBy}
}

// clearRow removes a row without recording a call, simulating a lost row.
func (f *fakeSiteRows) clearRow(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, path)
}

func (f *fakeSiteRows) row(path string) (ingresssite.Site, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[path]
	return row, ok
}

func (f *fakeSiteRows) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

func (f *fakeSiteRows) upserts() []fakeSiteUpsert {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSiteUpsert(nil), f.upsert...)
}

func (f *fakeSiteRows) deletes() []fakeSiteDelete {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSiteDelete(nil), f.delete...)
}

func (f *fakeSiteRows) UpsertSite(_ context.Context, path string, namespaceID uint64, managedBy string) (ingresssite.Site, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upsertErr != nil {
		return ingresssite.Site{}, f.upsertErr
	}
	row, ok := f.rows[path]
	if ok {
		row.NamespaceID = namespaceID
		row.ManagedBy = managedBy
	} else {
		f.nextID++
		row = ingresssite.Site{ID: f.nextID, Path: path, NamespaceID: namespaceID, ManagedBy: managedBy}
	}
	f.rows[path] = row
	f.upsert = append(f.upsert, fakeSiteUpsert{path: path, namespaceID: namespaceID, managedBy: managedBy})
	return row, nil
}

func (f *fakeSiteRows) DeleteSite(_ context.Context, path, managedBy string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return 0, f.deleteErr
	}
	row, ok := f.rows[path]
	if !ok || row.ManagedBy != managedBy {
		return 0, nil
	}
	delete(f.rows, path)
	f.delete = append(f.delete, fakeSiteDelete{path: path, managedBy: managedBy})
	return 1, nil
}

func (f *fakeSiteRows) GetSite(_ context.Context, path string) (ingresssite.Site, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return ingresssite.Site{}, f.getErr
	}
	row, ok := f.rows[path]
	if !ok {
		return ingresssite.Site{}, fmt.Errorf("%w: %s", ingresssite.ErrSiteNotFound, path)
	}
	return row, nil
}
