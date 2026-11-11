package sites

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/sitecheck"
	"github.com/0xJacky/Nginx-UI/model"
)

// TestFilterNavigationSites proves the local navigation view does not depend on
// the controller site table: with no controller ids at all, every local
// site-check entry is returned. The runtime view still filters by the ids
// targeted at that node until the runtime navigation read moves to the node
// module.
func TestFilterNavigationSites(t *testing.T) {
	sites := []*sitecheck.SiteInfo{
		{SiteConfig: model.SiteConfig{SiteID: 1}},
		nil,
		{SiteConfig: model.SiteConfig{SiteID: 2}},
	}

	local := filterNavigationSites(sites, false, nil)
	if len(local) != 2 {
		t.Fatalf("local filter returned %d sites, want 2", len(local))
	}
	if local[0].SiteID != 1 || local[1].SiteID != 2 {
		t.Fatalf("local filter ids = %d,%d, want 1,2", local[0].SiteID, local[1].SiteID)
	}

	runtimeNone := filterNavigationSites(sites, true, map[uint64]struct{}{})
	if len(runtimeNone) != 0 {
		t.Fatalf("runtime filter with no allowed ids returned %d sites, want 0", len(runtimeNone))
	}

	runtimeOne := filterNavigationSites(sites, true, map[uint64]struct{}{2: {}})
	if len(runtimeOne) != 1 || runtimeOne[0].SiteID != 2 {
		t.Fatalf("runtime filter returned %+v, want only site 2", runtimeOne)
	}
}
