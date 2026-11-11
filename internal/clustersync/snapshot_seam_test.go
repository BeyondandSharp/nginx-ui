package clustersync

import (
	"context"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodesnapshot"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// stubLocalSnapshot replaces the local full core's node snapshot for one test.
// Sites and streams share the seam: production asks the nginx-management-node
// module once and both collectors read their records from the same snapshot.
func stubLocalSnapshot(t *testing.T, snapshot nodesnapshot.Snapshot) {
	t.Helper()
	original := localNodeSnapshot
	localNodeSnapshot = func(context.Context) (nodesnapshot.Snapshot, error) {
		return snapshot, nil
	}
	t.Cleanup(func() { localNodeSnapshot = original })
}

// stubLocalSnapshotError makes the local full core's snapshot fail.
func stubLocalSnapshotError(t *testing.T, err error) {
	t.Helper()
	original := localNodeSnapshot
	localNodeSnapshot = func(context.Context) (nodesnapshot.Snapshot, error) {
		return nodesnapshot.Snapshot{}, err
	}
	t.Cleanup(func() { localNodeSnapshot = original })
}

// stubLocalSiteSnapshot is the site-only form of stubLocalSnapshot. It is kept
// because the site tests only care about the site records.
func stubLocalSiteSnapshot(t *testing.T, sites []nodesnapshot.Site) {
	t.Helper()
	stubLocalSnapshot(t, nodesnapshot.Snapshot{Sites: sites})
}

// stubLocalSiteSnapshotError makes the local full core's snapshot fail for the
// site tests.
func stubLocalSiteSnapshotError(t *testing.T, err error) {
	t.Helper()
	stubLocalSnapshotError(t, err)
}

// snapshotSitesFromController projects controller site rows onto the node
// snapshot shape. It exists only to keep the pre-migration tests, which still
// create controller rows, exercising the same scenarios through the new
// source. No production code reads the controller site table.
func snapshotSitesFromController(t *testing.T, db *gorm.DB) []nodesnapshot.Site {
	t.Helper()
	var sites []*model.Site
	if err := db.Order("id").Find(&sites).Error; err != nil {
		t.Fatalf("list controller sites: %v", err)
	}
	snapshot := make([]nodesnapshot.Site, 0, len(sites))
	for _, site := range sites {
		snapshot = append(snapshot, nodesnapshot.Site{
			ID:            site.ID,
			Path:          site.Path,
			Description:   site.Description,
			Advanced:      site.Advanced,
			NamespaceID:   site.NamespaceID,
			SyncNodeIDs:   site.SyncNodeIDs,
			RemoteEnabled: site.RemoteEnabled,
			ManagedBy:     site.ManagedBy,
		})
	}
	return snapshot
}
