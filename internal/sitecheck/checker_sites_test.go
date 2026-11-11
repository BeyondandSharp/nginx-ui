package sitecheck

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useSiteSourceForTest replaces the local-node inventory and file content
// seams, so the checker collects from a fake node instead of the
// nginx-management module.
func useSiteSourceForTest(
	t *testing.T,
	inventory func(context.Context) ([]agentapi.InventoryEntry, error),
	read func(string) ([]byte, error),
) {
	t.Helper()

	previousInventory, previousRead := siteInventory, readSiteConfigFile
	siteInventory, readSiteConfigFile = inventory, read
	t.Cleanup(func() {
		siteInventory, readSiteConfigFile = previousInventory, previousRead
	})
}

// useSiteCheckConfRoot points the nginx configuration root at a temporary
// directory, so URL parsing never consults the host nginx installation.
func useSiteCheckConfRoot(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	previous := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = root
	t.Cleanup(func() { settings.NginxSettings.ConfigDir = previous })

	return root
}

func useSiteCheckEnabled(t *testing.T, enabled bool) {
	t.Helper()

	previous := settings.SiteCheckSettings.Enabled
	settings.SiteCheckSettings.Enabled = enabled
	t.Cleanup(func() { settings.SiteCheckSettings.Enabled = previous })
}

func TestCollectSitesUsesEnabledNodeInventory(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)
	useSiteCheckEnabled(t, true)
	root := useSiteCheckConfRoot(t)

	store := newFakeSiteConfigStore(true)
	store.siteIndex = 5
	useSiteConfigStoreForTest(t, store)

	enabledPath := filepath.Join(root, "sites-available", "example.com.conf")
	disabledPath := filepath.Join(root, "sites-available", "disabled.example.com.conf")
	contents := map[string]string{
		enabledPath: `
server {
    listen 443 ssl;
    server_name example.com www.example.com;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
`,
		disabledPath: `
server {
    listen 80;
    server_name disabled.example.com;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
`,
	}
	var readPaths []string
	useSiteSourceForTest(t,
		func(context.Context) ([]agentapi.InventoryEntry, error) {
			return []agentapi.InventoryEntry{
				// The inventory entry name is only a label: the site name is the
				// base name of the configuration file the entry points at.
				{Name: "example.com", Path: enabledPath, Kind: "site", Enabled: true},
				{Name: "disabled.example.com.conf", Path: disabledPath, Kind: "site", Enabled: false},
				{Name: "example.pem", Path: filepath.Join(root, "ssl", "example.pem"), Kind: "certificate", Enabled: true},
			}, nil
		},
		func(path string) ([]byte, error) {
			readPaths = append(readPaths, path)
			content, ok := contents[path]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(content), nil
		})

	checker := NewSiteChecker(DefaultCheckOptions())
	checker.CollectSites()

	sites := checker.GetSites()
	require.Len(t, sites, 2)
	assert.Equal(t, []string{enabledPath}, readPaths, "only enabled site files are read")
	for _, url := range []string{"https://example.com", "https://www.example.com"} {
		info, ok := sites[url]
		require.True(t, ok, "missing collected site %s", url)
		assert.Equal(t, "example.com.conf", info.SiteName)
		assert.Equal(t, uint64(5), info.SiteIndex)
		assert.Equal(t, uint64(5), info.SiteID)
		assert.Equal(t, extractDomainName(url), info.Name)
		assert.Equal(t, StatusChecking, info.Status)
		assert.True(t, info.EffectiveHealthCheckEnabled)
		assert.Empty(t, info.HealthCheckDisabledReason)
		assert.NotZero(t, info.ID, "each collected URL must have a stored site config")
	}
}

func TestCollectSitesInventoryFailureCollectsNothing(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)

	useSiteConfigStoreForTest(t, newFakeSiteConfigStore(true))
	useSiteSourceForTest(t,
		func(context.Context) ([]agentapi.InventoryEntry, error) {
			return nil, errors.New("local module host is not available")
		},
		func(string) ([]byte, error) {
			t.Fatal("a site file must not be read without an inventory")
			return nil, nil
		})

	checker := NewSiteChecker(DefaultCheckOptions())
	checker.sites["https://stale.example.com"] = &SiteInfo{Name: "stale.example.com"}
	checker.CollectSites()

	assert.Empty(t, checker.GetSites(), "a failed inventory collects no sites")
}

// TestCollectSitesIgnoresControllerSiteIndex pins that the controller site
// index is not a fallback source: an indexed entry that the node inventory does
// not report produces no checked sites.
func TestCollectSitesIgnoresControllerSiteIndex(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)

	useSiteConfigStoreForTest(t, newFakeSiteConfigStore(true))
	useSiteSourceForTest(t,
		func(context.Context) ([]agentapi.InventoryEntry, error) {
			return []agentapi.InventoryEntry{}, nil
		},
		func(string) ([]byte, error) {
			t.Fatal("an empty inventory must not read any file")
			return nil, nil
		})

	const name = "index-only.conf"
	site.IndexedSites[name] = &site.Index{Path: name, Urls: []string{"http://index-only.example.com"}}
	t.Cleanup(func() { delete(site.IndexedSites, name) })

	checker := NewSiteChecker(DefaultCheckOptions())
	checker.CollectSites()

	assert.Empty(t, checker.GetSites())
}

func TestCollectSitesSkipsUnreadableSiteFile(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)
	useSiteCheckEnabled(t, true)
	root := useSiteCheckConfRoot(t)

	store := newFakeSiteConfigStore(true)
	useSiteConfigStoreForTest(t, store)

	goodPath := filepath.Join(root, "sites-available", "ok.example.com.conf")
	badPath := filepath.Join(root, "sites-available", "broken.example.com.conf")
	useSiteSourceForTest(t,
		func(context.Context) ([]agentapi.InventoryEntry, error) {
			return []agentapi.InventoryEntry{
				{Name: "ok.example.com.conf", Path: goodPath, Kind: "site", Enabled: true},
				{Name: "broken.example.com.conf", Path: badPath, Kind: "site", Enabled: true},
			}, nil
		},
		func(path string) ([]byte, error) {
			if path == badPath {
				return nil, os.ErrPermission
			}
			return []byte(`
server {
    listen 80;
    server_name ok.example.com;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
`), nil
		})

	checker := NewSiteChecker(DefaultCheckOptions())
	checker.CollectSites()

	sites := checker.GetSites()
	require.Len(t, sites, 1)
	assert.Contains(t, sites, "http://ok.example.com")
}

func TestCollectSitesKeepsSiteConfigAssociationAndState(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)
	useSiteCheckEnabled(t, true)
	root := useSiteCheckConfRoot(t)

	const (
		siteName = "keep.example.com.conf"
		siteURL  = "https://keep.example.com"
	)
	configPath := filepath.Join(root, "sites-available", siteName)

	store := newFakeSiteConfigStore(true)
	store.siteIndex = 3
	store.configs = []*model.SiteConfig{{
		Model:              model.Model{ID: 42},
		SiteKey:            canonicalSiteKeyWithIndex(3, siteName, siteURL),
		SiteName:           siteName,
		SiteIndex:          3,
		SiteID:             3,
		Host:               "keep.example.com:443",
		Port:               443,
		Scheme:             "https",
		DisplayURL:         siteURL,
		HealthCheckEnabled: false,
	}}
	useSiteConfigStoreForTest(t, store)

	useSiteSourceForTest(t,
		func(context.Context) ([]agentapi.InventoryEntry, error) {
			return []agentapi.InventoryEntry{
				{Name: siteName, Path: configPath, Kind: "site", Enabled: true},
			}, nil
		},
		func(string) ([]byte, error) {
			return []byte(`
server {
    listen 443 ssl;
    server_name keep.example.com;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
`), nil
		})

	checker := NewSiteChecker(DefaultCheckOptions())
	checker.CollectSites()

	info, ok := checker.GetSites()[siteURL]
	require.True(t, ok)
	assert.Equal(t, uint64(42), info.ID)
	assert.Equal(t, siteName, info.SiteName)
	assert.False(t, info.HealthCheckEnabled)
	assert.Equal(t, "site", info.HealthCheckDisabledReason)
	assert.False(t, info.EffectiveHealthCheckEnabled)

	// A re-collection must keep the last probe result for a URL that is still
	// present, while rebuilding the rest from the node inventory.
	info.Status = StatusOnline
	info.StatusCode = 200
	info.ResponseTime = 12
	checker.CollectSites()

	again, ok := checker.GetSites()[siteURL]
	require.True(t, ok)
	assert.Equal(t, StatusOnline, again.Status)
	assert.Equal(t, 200, again.StatusCode)
	assert.Equal(t, int64(12), again.ResponseTime)
	assert.Equal(t, uint64(42), again.ID)
}

// TestPerformRefreshSweepCollectsFromNodeInventory covers the service wiring:
// one refresh sweep collects the node inventory before probing.
func TestPerformRefreshSweepCollectsFromNodeInventory(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)
	// Global probing is off, so the sweep only exercises collection.
	useSiteCheckEnabled(t, false)
	root := useSiteCheckConfRoot(t)

	useSiteConfigStoreForTest(t, newFakeSiteConfigStore(true))

	configPath := filepath.Join(root, "sites-available", "refresh.example.com.conf")
	useSiteSourceForTest(t,
		func(context.Context) ([]agentapi.InventoryEntry, error) {
			return []agentapi.InventoryEntry{
				{Name: "refresh.example.com.conf", Path: configPath, Kind: "site", Enabled: true},
			}, nil
		},
		func(string) ([]byte, error) {
			return []byte(`
server {
    listen 80;
    server_name refresh.example.com;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
`), nil
		})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	service := &Service{
		checker:         NewSiteChecker(DefaultCheckOptions()),
		ctx:             ctx,
		cancel:          cancel,
		settingsChanged: make(chan struct{}, 1),
	}

	service.performRefreshSweep()

	assert.Equal(t, 1, service.checker.GetSiteCount())
	assert.Contains(t, service.checker.GetSites(), "http://refresh.example.com")
}
