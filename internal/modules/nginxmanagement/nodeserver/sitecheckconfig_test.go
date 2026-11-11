package nodeserver

import (
	"context"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// testSiteConfig returns one full site-check config, including nested JSON
// settings, as the controller sends it.
func testSiteConfig() model.SiteConfig {
	return model.SiteConfig{
		SiteKey:            "example.conf|https://example.com:443",
		SiteName:           "example.conf",
		SiteID:             3,
		SiteIndex:          3,
		Host:               "example.com:443",
		Port:               443,
		Scheme:             "https",
		DisplayURL:         "https://example.com",
		CustomOrder:        2,
		HealthCheckEnabled: false,
		CheckInterval:      120,
		Timeout:            5,
		UserAgent:          "custom-agent",
		MaxRedirects:       1,
		FollowRedirects:    false,
		CheckFavicon:       false,
		HealthCheckConfig: &model.HealthCheckConfig{
			Protocol:       "https",
			Method:         "HEAD",
			Path:           "/health",
			ExpectedStatus: []int{204},
			Headers:        map[string]string{"X-Probe": "node"},
		},
		HealthCheckAlert: &model.SiteHealthAlertConfig{
			Enabled:          true,
			StatusCodes:      []int{500, 502},
			FailureThreshold: 2,
		},
	}
}

func TestListSiteConfigsEmpty(t *testing.T) {
	store := openSiteStore(t)

	result, err := store.ListSiteConfigs(context.Background())
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Empty(t, result.Configs)
}

func TestUpsertSiteConfigCreatesFullRecord(t *testing.T) {
	store := openSiteStore(t)
	in := testSiteConfig()

	result, err := store.UpsertSiteConfig(context.Background(), SiteConfigUpsertParams{Config: in})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotZero(t, result.Config.ID, "a created config gets a database identity")
	require.Equal(t, in.SiteKey, result.Config.SiteKey)
	require.Equal(t, in.SiteName, result.Config.SiteName)
	require.Equal(t, in.SiteIndex, result.Config.SiteIndex)
	require.Equal(t, in.Host, result.Config.Host)
	require.Equal(t, in.Port, result.Config.Port)
	require.False(t, result.Config.HealthCheckEnabled, "a false health-check switch must be stored")
	require.Equal(t, in.CheckInterval, result.Config.CheckInterval)
	require.NotNil(t, result.Config.HealthCheckConfig)
	require.Equal(t, "HEAD", result.Config.HealthCheckConfig.Method)
	require.Equal(t, map[string]string{"X-Probe": "node"}, result.Config.HealthCheckConfig.Headers)
	require.NotNil(t, result.Config.HealthCheckAlert)
	require.Equal(t, 2, result.Config.HealthCheckAlert.FailureThreshold)

	list, err := store.ListSiteConfigs(context.Background())
	require.NoError(t, err)
	require.Len(t, list.Configs, 1)
	require.Equal(t, result.Config.ID, list.Configs[0].ID)
}

func TestUpsertSiteConfigPreservesIdentityOnUpdate(t *testing.T) {
	store := openSiteStore(t)
	created, err := store.UpsertSiteConfig(context.Background(), SiteConfigUpsertParams{Config: testSiteConfig()})
	require.NoError(t, err)
	original := created.Config
	require.NotZero(t, original.CreatedAt)

	updates := testSiteConfig()
	updates.Host = "example.com:8443"
	updates.Port = 8443
	updates.DisplayURL = "https://example.com:8443"
	updates.Timeout = 30
	updates.HealthCheckEnabled = true

	updated, err := store.UpsertSiteConfig(context.Background(), SiteConfigUpsertParams{Config: updates})
	require.NoError(t, err)
	require.Equal(t, original.ID, updated.Config.ID, "the site key keeps the row identity")
	require.Equal(t, original.CreatedAt, updated.Config.CreatedAt, "an update must not rewrite the creation timestamp")
	require.Equal(t, "example.com:8443", updated.Config.Host)
	require.Equal(t, 30, updated.Config.Timeout)
	require.True(t, updated.Config.HealthCheckEnabled)

	var count int64
	require.NoError(t, store.DB().Model(&model.SiteConfig{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestUpsertSiteConfigPreservesIncomingID(t *testing.T) {
	store := openSiteStore(t)
	in := testSiteConfig()
	in.Model = model.Model{ID: 42}

	result, err := store.UpsertSiteConfig(context.Background(), SiteConfigUpsertParams{Config: in})
	require.NoError(t, err)
	require.EqualValues(t, 42, result.Config.ID, "the controller seed keeps its ids")
}

func TestUpsertSiteConfigRequiresIdentity(t *testing.T) {
	store := openSiteStore(t)
	_, err := store.UpsertSiteConfig(context.Background(), SiteConfigUpsertParams{Config: model.SiteConfig{}})
	require.ErrorContains(t, err, "id or a site_key")
}

func TestUpdateSiteConfigFieldsPatchesOnlyGivenColumns(t *testing.T) {
	store := openSiteStore(t)
	created, err := store.UpsertSiteConfig(context.Background(), SiteConfigUpsertParams{Config: testSiteConfig()})
	require.NoError(t, err)
	id := created.Config.ID

	updated, err := store.UpdateSiteConfigFields(context.Background(), SiteConfigUpdateFieldsParams{
		ID: id,
		Fields: map[string]any{
			"site_key":    "example.conf|https://example.com:8443",
			"site_name":   "example.conf",
			"site_id":     uint64(7),
			"site_index":  uint64(7),
			"host":        "example.com:8443",
			"port":        8443,
			"scheme":      "https",
			"display_url": "https://example.com:8443",
		},
	})
	require.NoError(t, err)
	require.Equal(t, id, updated.Config.ID)
	require.Equal(t, "example.conf|https://example.com:8443", updated.Config.SiteKey)
	require.EqualValues(t, 7, updated.Config.SiteIndex)
	require.Equal(t, "example.com:8443", updated.Config.Host)
	require.Equal(t, 8443, updated.Config.Port)

	// Health-check columns are not part of the sitelist patch.
	require.Equal(t, 120, updated.Config.CheckInterval)
	require.Equal(t, "custom-agent", updated.Config.UserAgent)
	require.NotNil(t, updated.Config.HealthCheckConfig)
	require.Equal(t, "HEAD", updated.Config.HealthCheckConfig.Method)
}

func TestUpdateSiteConfigFieldsRejectsUnknownColumn(t *testing.T) {
	store := openSiteStore(t)
	_, err := store.UpdateSiteConfigFields(context.Background(), SiteConfigUpdateFieldsParams{
		ID:     1,
		Fields: map[string]any{"check_interval": 30},
	})
	require.ErrorContains(t, err, "does not support field")
}

func TestUpdateSiteConfigFieldsRequiresIDAndFields(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()

	_, err := store.UpdateSiteConfigFields(ctx, SiteConfigUpdateFieldsParams{Fields: map[string]any{"host": "h:80"}})
	require.ErrorContains(t, err, "requires an id")
	_, err = store.UpdateSiteConfigFields(ctx, SiteConfigUpdateFieldsParams{ID: 1})
	require.ErrorContains(t, err, "requires fields")
}

func TestDeleteSiteConfigsByIndexes(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()
	for i, index := range []uint64{1, 2, 2} {
		in := testSiteConfig()
		in.SiteKey = []string{"k1", "k2", "k3"}[i]
		in.SiteIndex = index
		in.Host = "example.com:80"
		_, err := store.UpsertSiteConfig(ctx, SiteConfigUpsertParams{Config: in})
		require.NoError(t, err)
	}

	result, err := store.DeleteSiteConfigsByIndexes(ctx, []uint64{2})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.EqualValues(t, 2, result.Deleted)

	empty, err := store.DeleteSiteConfigsByIndexes(ctx, nil)
	require.NoError(t, err)
	require.Zero(t, empty.Deleted)

	list, err := store.ListSiteConfigs(ctx)
	require.NoError(t, err)
	require.Len(t, list.Configs, 1)
	require.EqualValues(t, 1, list.Configs[0].SiteIndex)
}

func TestDeleteAllSiteConfigs(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()
	in := testSiteConfig()
	in.SiteKey = "delete-all"
	_, err := store.UpsertSiteConfig(ctx, SiteConfigUpsertParams{Config: in})
	require.NoError(t, err)

	result, err := store.DeleteAllSiteConfigs(ctx)
	require.NoError(t, err)
	require.True(t, result.OK)
	require.EqualValues(t, 1, result.Deleted)

	list, err := store.ListSiteConfigs(ctx)
	require.NoError(t, err)
	require.Empty(t, list.Configs)
}

func TestSiteConfigsByIndexOrdersNewestFirst(t *testing.T) {
	store := openSiteStore(t)
	older := time.Date(2026, time.July, 1, 12, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	rows := []model.SiteConfig{
		{SiteKey: "older", SiteIndex: 9, Host: "old.example:80", Model: model.Model{CreatedAt: older, UpdatedAt: older}},
		{SiteKey: "newer", SiteIndex: 9, Host: "new.example:80", Model: model.Model{CreatedAt: newer, UpdatedAt: newer}},
		{SiteKey: "other", SiteIndex: 4, Host: "other.example:80"},
	}
	require.NoError(t, store.DB().Create(&rows).Error)

	result, err := store.SiteConfigsByIndex(context.Background(), 9)
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Len(t, result.Configs, 2)
	require.Equal(t, "newer", result.Configs[0].SiteKey)
	require.Equal(t, "older", result.Configs[1].SiteKey)
}

func TestResolveSiteIndexCreatesRow(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()
	path := "sites-available/resolved.example"

	created, err := store.ResolveSiteIndex(ctx, SiteResolveIndexParams{SiteName: "resolved.example", Path: path})
	require.NoError(t, err)
	require.True(t, created.OK)
	require.NotZero(t, created.ID)
	require.Equal(t, path, created.Path)

	again, err := store.ResolveSiteIndex(ctx, SiteResolveIndexParams{SiteName: "resolved.example", Path: path})
	require.NoError(t, err)
	require.Equal(t, created.ID, again.ID, "an existing row is reused, not duplicated")

	var count int64
	require.NoError(t, store.DB().Model(&model.Site{}).Where("path = ?", path).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestResolveSiteIndexKeepsExistingOwner(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()
	path := "sites-available/ingress-owned"
	upserted, err := store.UpsertSite(ctx, SiteUpsertParams{Path: path, NamespaceID: 5, ManagedBy: "ingress:demo"})
	require.NoError(t, err)

	resolved, err := store.ResolveSiteIndex(ctx, SiteResolveIndexParams{SiteName: "ingress-owned", Path: path})
	require.NoError(t, err)
	require.Equal(t, upserted.ID, resolved.ID)

	row, err := store.GetSiteByPath(ctx, path)
	require.NoError(t, err)
	require.Equal(t, "ingress:demo", row.Site.ManagedBy, "resolving an index must not take the row over")
	require.EqualValues(t, 5, row.Site.NamespaceID)
}

func TestResolveSiteIndexRequiresPath(t *testing.T) {
	store := openSiteStore(t)
	_, err := store.ResolveSiteIndex(context.Background(), SiteResolveIndexParams{SiteName: "example.conf"})
	require.ErrorContains(t, err, "requires a path")
}
