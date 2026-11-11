package sitecheck

import (
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// useSiteConfigStoreForTest installs store and restores the previous store when
// the test ends.
func useSiteConfigStoreForTest(t *testing.T, store SiteConfigStore) {
	t.Helper()
	t.Cleanup(setSiteConfigStore(store))
}

// useNilControllerDB removes the controller database for the test, so a test
// that accidentally falls back to it fails loudly instead of passing on stale
// rows.
func useNilControllerDB(t *testing.T) {
	t.Helper()
	previous := model.UseDB()
	model.Use(nil)
	t.Cleanup(func() { model.Use(previous) })
}

func TestGetOrCreateSiteConfigUsesNodeStore(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)

	store := newFakeSiteConfigStore(true)
	store.siteIndex = 9
	useSiteConfigStoreForTest(t, store)

	config := getOrCreateSiteConfigForURL("example.conf", "https://example.com")
	if config == nil {
		t.Fatal("getOrCreateSiteConfigForURL returned nil")
	}
	if config.ID == 0 {
		t.Fatal("the node store must assign the row identity")
	}
	if config.SiteIndex != 9 || config.SiteID != 9 {
		t.Fatalf("site index = %d/%d, want 9/9", config.SiteIndex, config.SiteID)
	}
	wantKey := canonicalSiteKeyWithIndex(9, "example.conf", "https://example.com")
	if config.SiteKey != wantKey {
		t.Fatalf("site key = %q, want %q", config.SiteKey, wantKey)
	}
	if save, _, _ := store.calls(); save != 1 {
		t.Fatalf("save calls = %d, want 1", save)
	}

	// A second lookup is served by the site config cache.
	again := getOrCreateSiteConfigForURL("example.conf", "https://example.com")
	if again.ID != config.ID {
		t.Fatalf("cached id = %d, want %d", again.ID, config.ID)
	}
	if save, _, _ := store.calls(); save != 1 {
		t.Fatalf("cache hit saved again: save calls = %d, want 1", save)
	}
}

func TestResolveSiteIndexUsesNodeStore(t *testing.T) {
	store := newFakeSiteConfigStore(true)
	store.siteIndex = 4
	useSiteConfigStoreForTest(t, store)

	if got := resolveSiteIndexByName("example.conf"); got != 4 {
		t.Fatalf("resolveSiteIndexByName = %d, want 4", got)
	}
	if store.resolveCalls != 1 {
		t.Fatalf("resolve calls = %d, want 1", store.resolveCalls)
	}
	if got := resolveSiteIndexByName("  "); got != 0 {
		t.Fatalf("empty site name resolved to %d, want 0", got)
	}
	if store.resolveCalls != 1 {
		t.Fatalf("an empty site name reached the store: resolve calls = %d", store.resolveCalls)
	}
}

func TestUpdateSiteListFieldsUsesNodeStore(t *testing.T) {
	store := newFakeSiteConfigStore(true)
	store.configs = []*model.SiteConfig{{
		Model:   model.Model{ID: 5},
		SiteKey: "old-key",
		Host:    "old.example:80",
	}}
	useSiteConfigStoreForTest(t, store)
	useNilControllerDB(t)

	config := &model.SiteConfig{Model: model.Model{ID: 5}, SiteKey: "old-key"}
	fields := map[string]any{
		"site_key":    "new-key",
		"site_name":   "example.conf",
		"site_id":     uint64(3),
		"site_index":  uint64(3),
		"host":        "new.example:443",
		"port":        443,
		"scheme":      "https",
		"display_url": "https://new.example",
	}
	if err := updateSiteListFieldsOnly(nil, config, fields); err != nil {
		t.Fatalf("updateSiteListFieldsOnly returned error: %v", err)
	}
	if config.SiteKey != "new-key" || config.SiteName != "example.conf" ||
		config.SiteID != 3 || config.SiteIndex != 3 || config.Host != "new.example:443" ||
		config.Port != 443 || config.Scheme != "https" || config.DisplayURL != "https://new.example" {
		t.Fatalf("the node result was not copied onto the cached config: %+v", config)
	}
	if _, update, _ := store.calls(); update != 1 {
		t.Fatalf("update calls = %d, want 1", update)
	}
}

func TestFindSiteConfigByIndexSkipsLegacyRepairForNodeStore(t *testing.T) {
	now := time.Now()
	store := newFakeSiteConfigStore(true)
	store.configs = []*model.SiteConfig{
		{Model: model.Model{ID: 1, UpdatedAt: now}, SiteIndex: 3, Host: "a.example:443", Scheme: "https"},
		{Model: model.Model{ID: 2, UpdatedAt: now}, SiteIndex: 3, Host: "b.example:443", Scheme: "https"},
	}
	useSiteConfigStoreForTest(t, store)
	useNilControllerDB(t)

	config, err := findSiteConfigByIndex(3, "", "b.example:443", "")
	if err != nil {
		t.Fatalf("findSiteConfigByIndex returned error: %v", err)
	}
	if config.ID != 2 {
		t.Fatalf("config id = %d, want 2", config.ID)
	}
	if _, _, remove := store.calls(); remove != 0 {
		t.Fatalf("legacy duplicate repair ran on a node-backed store: delete calls = %d", remove)
	}
}

// TestReconcileSiteConfigSkipsControllerTableForNodeStore plants a dirty
// controller record and checks that a node-backed store skips the
// controller-table repair instead of rewriting it.
func TestReconcileSiteConfigSkipsControllerTableForNodeStore(t *testing.T) {
	originalDB := model.UseDB()
	originalSiteConfig := query.SiteConfig
	originalSite := query.Site
	t.Cleanup(func() {
		model.Use(originalDB)
		query.SiteConfig = originalSiteConfig
		query.Site = originalSite
	})

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("failed to get sql.DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Site{}, &model.SiteConfig{}); err != nil {
		t.Fatalf("failed to migrate test database: %v", err)
	}
	model.Use(db)
	q := query.Use(db)
	query.SiteConfig = &q.SiteConfig
	query.Site = &q.Site

	legacy := &model.SiteConfig{SiteName: "legacy.conf", Host: "legacy.example:80", Port: 80, Scheme: "http"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatalf("failed to seed the dirty site config: %v", err)
	}

	store := newFakeSiteConfigStore(true)
	useSiteConfigStoreForTest(t, store)

	ReconcileSiteConfigSiteIDsIfDirty()

	var got model.SiteConfig
	if err := db.First(&got, legacy.ID).Error; err != nil {
		t.Fatalf("failed to reload the site config: %v", err)
	}
	if got.SiteKey != "" || got.SiteIndex != 0 || got.SiteID != 0 {
		t.Fatalf("controller-table reconciliation ran on a node-backed store: %+v", got)
	}
	var sites int64
	if err := db.Model(&model.Site{}).Count(&sites).Error; err != nil {
		t.Fatalf("failed to count controller sites: %v", err)
	}
	if sites != 0 {
		t.Fatalf("reconciliation created %d controller site rows, want 0", sites)
	}
}

func TestLoadAllSiteConfigsUsesStore(t *testing.T) {
	InvalidateSiteConfigCache()
	t.Cleanup(InvalidateSiteConfigCache)

	store := newFakeSiteConfigStore(true)
	store.configs = []*model.SiteConfig{
		{Model: model.Model{ID: 1}, SiteKey: "example.conf|https://example.com:443"},
		{Model: model.Model{ID: 2}, Host: "legacy.example:80"},
	}
	useSiteConfigStoreForTest(t, store)

	if err := loadAllSiteConfigs(); err != nil {
		t.Fatalf("loadAllSiteConfigs returned error: %v", err)
	}
	if _, ok := getCachedSiteConfig("example.conf|https://example.com:443"); !ok {
		t.Fatal("a keyed config was not cached")
	}
	if _, ok := getCachedSiteConfig("legacy:legacy.example:80"); !ok {
		t.Fatal("a config without a site key was not cached under the legacy host key")
	}
}
