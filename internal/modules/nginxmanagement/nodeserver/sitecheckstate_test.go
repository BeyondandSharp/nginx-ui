package nodeserver

import (
	"context"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// siteCheckStateKey is the site-key identity the alert state tests use.
const siteCheckStateKey = "example.conf|https://example.com:443"

func TestGetSiteCheckStateReportsAbsent(t *testing.T) {
	store := openSiteStore(t)

	result, err := store.GetSiteCheckState(context.Background(), siteCheckStateKey)
	require.NoError(t, err)
	require.True(t, result.OK)
	require.False(t, result.Found)
	require.Zero(t, result.State.ID)
	require.Empty(t, result.State.SiteKey)
}

func TestUpsertSiteCheckStateCreates(t *testing.T) {
	store := openSiteStore(t)
	notifiedAt := time.Date(2026, time.July, 30, 12, 0, 0, 0, time.UTC)

	result, err := store.UpsertSiteCheckState(context.Background(), SiteCheckState{
		SiteKey:             siteCheckStateKey,
		LastStatus:          "down",
		ConsecutiveFailures: 2,
		FailureNotified:     true,
		LastNotifiedAt:      &notifiedAt,
	})
	require.NoError(t, err)
	require.True(t, result.OK)
	require.NotZero(t, result.State.ID, "a created state gets a database identity")
	require.Equal(t, siteCheckStateKey, result.State.SiteKey)
	require.Equal(t, "down", result.State.LastStatus)
	require.Equal(t, 2, result.State.ConsecutiveFailures)
	require.True(t, result.State.FailureNotified)
	require.NotNil(t, result.State.LastNotifiedAt)
	require.True(t, notifiedAt.Equal(*result.State.LastNotifiedAt))

	loaded, err := store.GetSiteCheckState(context.Background(), siteCheckStateKey)
	require.NoError(t, err)
	require.True(t, loaded.OK)
	require.True(t, loaded.Found)
	require.Equal(t, result.State, loaded.State)

	var count int64
	require.NoError(t, store.DB().Model(&model.SiteHealthAlertState{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestUpsertSiteCheckStateUpdatesInPlace(t *testing.T) {
	store := openSiteStore(t)
	createdAt := time.Date(2026, time.July, 30, 12, 0, 0, 0, time.UTC)
	notifiedAt := createdAt.Add(5 * time.Minute)

	_, err := store.UpsertSiteCheckState(context.Background(), SiteCheckState{
		SiteKey:             siteCheckStateKey,
		LastStatus:          "down",
		ConsecutiveFailures: 3,
		FailureNotified:     true,
		LastNotifiedAt:      &notifiedAt,
	})
	require.NoError(t, err)

	var stored model.SiteHealthAlertState
	require.NoError(t, store.DB().Where("site_key = ?", siteCheckStateKey).First(&stored).Error)
	originalID := stored.ID
	originalCreatedAt := stored.CreatedAt
	require.NotZero(t, originalID)
	require.NotZero(t, originalCreatedAt)

	// Recovery clears the failure state and the notification timestamp.
	updated, err := store.UpsertSiteCheckState(context.Background(), SiteCheckState{
		SiteKey:             siteCheckStateKey,
		LastStatus:          "up",
		ConsecutiveFailures: 0,
		FailureNotified:     false,
		LastNotifiedAt:      nil,
	})
	require.NoError(t, err)
	require.Equal(t, originalID, updated.State.ID, "site_key keeps the row identity")
	require.Equal(t, "up", updated.State.LastStatus)
	require.Zero(t, updated.State.ConsecutiveFailures)
	require.False(t, updated.State.FailureNotified)
	require.Nil(t, updated.State.LastNotifiedAt)

	// Read into a fresh row: GORM does not clear a nullable pointer field of a
	// struct it scans into twice, and the stored column is NULL.
	var reloaded model.SiteHealthAlertState
	require.NoError(t, store.DB().Where("site_key = ?", siteCheckStateKey).First(&reloaded).Error)
	require.Equal(t, originalID, reloaded.ID)
	require.Equal(t, originalCreatedAt, reloaded.CreatedAt, "an update must not rewrite the creation timestamp")
	require.False(t, reloaded.UpdatedAt.Before(originalCreatedAt))
	require.Equal(t, "up", reloaded.LastStatus)
	require.Nil(t, reloaded.LastNotifiedAt)

	var count int64
	require.NoError(t, store.DB().Model(&model.SiteHealthAlertState{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestUpsertSiteCheckStateIgnoresIncomingID(t *testing.T) {
	store := openSiteStore(t)

	created, err := store.UpsertSiteCheckState(context.Background(), SiteCheckState{
		ID:                  99,
		SiteKey:             siteCheckStateKey,
		LastStatus:          "up",
		ConsecutiveFailures: 0,
	})
	require.NoError(t, err)
	require.NotEqualValues(t, 99, created.State.ID)
}

func TestSiteCheckStateRejectsEmptyKey(t *testing.T) {
	store := openSiteStore(t)
	ctx := context.Background()

	_, err := store.GetSiteCheckState(ctx, " ")
	require.ErrorContains(t, err, "site_key")
	_, err = store.GetSiteCheckState(ctx, "")
	require.ErrorContains(t, err, "site_key")

	_, err = store.UpsertSiteCheckState(ctx, SiteCheckState{SiteKey: " "})
	require.ErrorContains(t, err, "site_key")
	_, err = store.UpsertSiteCheckState(ctx, SiteCheckState{})
	require.ErrorContains(t, err, "site_key")
}
