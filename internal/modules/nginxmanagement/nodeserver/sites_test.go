package nodeserver

import (
	"context"
	"errors"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// openSiteStore opens a node database for the site-row tests.
func openSiteStore(t *testing.T) *Store {
	t.Helper()
	fixture := newNodeFixture(t)
	store, err := Open(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestUpsertSiteCreatesRowOnEmptyDatabase(t *testing.T) {
	store := openSiteStore(t)

	result, err := store.UpsertSite(context.Background(), SiteUpsertParams{
		Path:        "sites-available/ingress-demo",
		NamespaceID: 5,
		ManagedBy:   "ingress:demo",
	})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotZero(t, result.ID)
	require.Equal(t, "sites-available/ingress-demo", result.Path)

	row, err := store.GetSiteByPath(context.Background(), "sites-available/ingress-demo")
	require.NoError(t, err)
	require.True(t, row.OK)
	require.Equal(t, result.ID, row.Site.ID)
	require.Equal(t, "sites-available/ingress-demo", row.Site.Path)
	require.Equal(t, uint64(5), row.Site.NamespaceID)
	require.Equal(t, "ingress:demo", row.Site.ManagedBy)
}

func TestUpsertSiteIsIdempotent(t *testing.T) {
	store := openSiteStore(t)
	params := SiteUpsertParams{Path: "sites-available/ingress-same", NamespaceID: 5, ManagedBy: "ingress:same"}

	first, err := store.UpsertSite(context.Background(), params)
	require.NoError(t, err)
	second, err := store.UpsertSite(context.Background(), params)
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID, "a repeated upsert keeps the row identity")

	var count int64
	require.NoError(t, store.DB().Model(&model.Site{}).Where("path = ?", params.Path).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

// A row the site checker created without an owner, and a path updated with a
// new namespace, are taken over by the same clause the controller used.
func TestUpsertSiteTakesOverExistingRow(t *testing.T) {
	store := openSiteStore(t)
	existing := model.Site{Path: "sites-available/ingress-backfilled"}
	require.NoError(t, store.DB().Create(&existing).Error)

	result, err := store.UpsertSite(context.Background(), SiteUpsertParams{
		Path:        existing.Path,
		NamespaceID: 9,
		ManagedBy:   "ingress:backfilled",
	})
	require.NoError(t, err)
	require.Equal(t, existing.ID, result.ID, "the existing row is reused, not duplicated")

	row, err := store.GetSiteByPath(context.Background(), existing.Path)
	require.NoError(t, err)
	require.Equal(t, uint64(9), row.Site.NamespaceID)
	require.Equal(t, "ingress:backfilled", row.Site.ManagedBy)
}

func TestUpsertSiteRestoresSoftDeletedRow(t *testing.T) {
	store := openSiteStore(t)
	path := "sites-available/ingress-restored"
	existing := model.Site{Path: path, NamespaceID: 1, ManagedBy: "ingress:old"}
	require.NoError(t, store.DB().Create(&existing).Error)
	require.NoError(t, store.DB().Delete(&model.Site{}, existing.ID).Error)

	// A soft-deleted row is invisible to the scoped read.
	_, err := store.GetSiteByPath(context.Background(), path)
	require.ErrorIs(t, err, ErrSiteNotFound)

	result, err := store.UpsertSite(context.Background(), SiteUpsertParams{
		Path: path, NamespaceID: 3, ManagedBy: "ingress:new",
	})
	require.NoError(t, err)
	require.Equal(t, existing.ID, result.ID)

	var restored model.Site
	require.NoError(t, store.DB().Unscoped().Where("path = ?", path).First(&restored).Error)
	require.Nil(t, restored.DeletedAt)
	require.Equal(t, uint64(3), restored.NamespaceID)
	require.Equal(t, "ingress:new", restored.ManagedBy)
}

func TestDeleteSiteByPathRequiresManagedByMatch(t *testing.T) {
	store := openSiteStore(t)
	path := "sites-available/ingress-owned"
	_, err := store.UpsertSite(context.Background(), SiteUpsertParams{Path: path, ManagedBy: "ingress:owned"})
	require.NoError(t, err)

	result, err := store.DeleteSiteByPath(context.Background(), path, "ingress:other")
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Zero(t, result.Deleted, "another owner's row survives")
	_, err = store.GetSiteByPath(context.Background(), path)
	require.NoError(t, err)

	result, err = store.DeleteSiteByPath(context.Background(), path, "ingress:owned")
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Deleted)
	_, err = store.GetSiteByPath(context.Background(), path)
	require.ErrorIs(t, err, ErrSiteNotFound)
}

// The delete is unscoped, so a soft-deleted row of the same owner is removed
// rather than left behind to block a later insert.
func TestDeleteSiteByPathRemovesSoftDeletedRow(t *testing.T) {
	store := openSiteStore(t)
	path := "sites-available/ingress-soft"
	_, err := store.UpsertSite(context.Background(), SiteUpsertParams{Path: path, ManagedBy: "ingress:soft"})
	require.NoError(t, err)
	require.NoError(t, store.DB().Where("path = ?", path).Delete(&model.Site{}).Error)

	result, err := store.DeleteSiteByPath(context.Background(), path, "ingress:soft")
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Deleted)

	var count int64
	require.NoError(t, store.DB().Unscoped().Model(&model.Site{}).Where("path = ?", path).Count(&count).Error)
	require.Zero(t, count)
}

func TestGetSiteByPathReportsNotFound(t *testing.T) {
	store := openSiteStore(t)

	_, err := store.GetSiteByPath(context.Background(), "sites-available/missing")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrSiteNotFound)
	require.True(t, errors.Is(err, ErrSiteNotFound))
}

func TestSiteActionsRejectEmptyPath(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()

	_, err := store.UpsertSite(ctx, SiteUpsertParams{Path: " "})
	require.Error(t, err)
	_, err = store.DeleteSiteByPath(ctx, "", "ingress:x")
	require.Error(t, err)
	_, err = store.GetSiteByPath(ctx, "")
	require.Error(t, err)
}
