package notifystore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newStore(t *testing.T) (*storage.Broker, storageapi.Store, *gorm.DB) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Notification{}))
	broker := storage.NewBroker()
	require.NoError(t, notifystore.Initialize(db, broker))
	broker.Grant("reader", notifystore.Collection)
	client, err := broker.Client("reader", nil)
	require.NoError(t, err)
	return broker, client, db
}

func TestCreateRequiresBootstrap(t *testing.T) {
	notification := &model.Notification{Title: "early"}
	err := notifystore.Create(context.Background(), notification)
	require.ErrorIs(t, err, notifystore.ErrUnavailable)
}

func TestNotificationProviderRoundTrip(t *testing.T) {
	_, client, db := newStore(t)
	ctx := context.Background()

	notification := &model.Notification{
		Type: model.NotificationWarning, Title: "Disk", Content: "low space",
		URL: "#/preference", Details: map[string]any{"free": "1%"},
	}
	require.NoError(t, notifystore.Create(ctx, notification))
	require.NotZero(t, notification.ID)

	var stored model.Notification
	require.NoError(t, db.First(&stored, notification.ID).Error)
	require.Equal(t, "low space", stored.Content)

	got, err := client.Get(ctx, notifystore.Collection, itoa(notification.ID))
	require.NoError(t, err)
	require.Contains(t, string(got.Data), `"low space"`)

	page, err := client.List(ctx, storageapi.Query{Collection: notifystore.Collection})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
}

func TestNotificationProviderPaginationAndFilter(t *testing.T) {
	_, client, _ := newStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		require.NoError(t, notifystore.Create(ctx, &model.Notification{
			Type: model.NotificationInfo, Title: "info", Content: "x",
		}))
	}
	require.NoError(t, notifystore.Create(ctx, &model.Notification{
		Type: model.NotificationWarning, Title: "warn", Content: "x",
	}))

	page, err := client.List(ctx, storageapi.Query{Collection: notifystore.Collection, Limit: 2})
	require.NoError(t, err)
	require.Len(t, page.Records, 2)
	require.NotEmpty(t, page.Next)
	second, err := client.List(ctx, storageapi.Query{Collection: notifystore.Collection, Limit: 2, Cursor: page.Next})
	require.NoError(t, err)
	require.Len(t, second.Records, 2)

	warnings, err := client.List(ctx, storageapi.Query{
		Collection: notifystore.Collection,
		Where:      json.RawMessage(`{"type":1}`),
	})
	require.NoError(t, err)
	require.Len(t, warnings.Records, 1)
	require.Contains(t, string(warnings.Records[0].Data), "warn")
}

func TestNotificationProviderImmutabilityAndDelete(t *testing.T) {
	_, client, _ := newStore(t)
	ctx := context.Background()
	require.NoError(t, notifystore.Create(ctx, &model.Notification{
		Type: model.NotificationInfo, Title: "delete me",
	}))
	page, err := client.List(ctx, storageapi.Query{Collection: notifystore.Collection})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	id := page.Records[0].ID

	// Updates and batches are not supported for immutable notifications.
	_, err = client.Put(ctx, storageapi.Record{
		Collection: notifystore.Collection, ID: id, Data: json.RawMessage(`{"title":"x"}`),
	})
	require.Error(t, err)
	err = client.Batch(ctx, "", []storageapi.Mutation{{Collection: notifystore.Collection, Op: storageapi.OpPut}})
	require.Error(t, err)

	require.NoError(t, client.Delete(ctx, notifystore.Collection, id, nil))
	_, err = client.Get(ctx, notifystore.Collection, id)
	var storageErr *storageapi.Error
	require.True(t, errors.As(err, &storageErr))
	require.Equal(t, storageapi.CodeNotFound, storageErr.Code)

}

func itoa(value uint64) string {
	return fmt.Sprintf("%d", value)
}

func TestNotificationStoreDisableAndEnable(t *testing.T) {
	broker, client, db := newStore(t)
	ctx := context.Background()
	require.NoError(t, notifystore.Create(ctx, &model.Notification{
		Type: model.NotificationInfo, Title: "before disable",
	}))

	notifystore.Disable()
	err := notifystore.Create(ctx, &model.Notification{Title: "after disable"})
	require.ErrorIs(t, err, notifystore.ErrDisabled)
	_, err = client.List(ctx, storageapi.Query{Collection: notifystore.Collection})
	require.Error(t, err, "the provider is unregistered while disabled")

	require.NoError(t, notifystore.Enable(db, broker))
	require.NoError(t, notifystore.Create(ctx, &model.Notification{Title: "after enable"}))
}

func TestNotificationGetAndDeleteHelpers(t *testing.T) {
	_, _, _ = newStore(t)
	ctx := context.Background()
	notification := &model.Notification{
		Type: model.NotificationInfo, Title: "helper", Content: "body",
	}
	require.NoError(t, notifystore.Create(ctx, notification))
	require.NotZero(t, notification.ID)

	got, err := notifystore.Get(ctx, notification.ID)
	require.NoError(t, err)
	require.Equal(t, "body", got.Content)
	require.NoError(t, notifystore.Delete(ctx, notification.ID))
	_, err = notifystore.Get(ctx, notification.ID)
	require.Error(t, err)
}

func TestNotificationCountAndListHelper(t *testing.T) {
	_, client, _ := newStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		require.NoError(t, notifystore.Create(ctx, &model.Notification{
			Type: model.NotificationInfo, Title: "info",
		}))
	}
	require.NoError(t, notifystore.Create(ctx, &model.Notification{
		Type: model.NotificationWarning, Title: "warn",
	}))

	count, err := client.Count(ctx, storageapi.Query{Collection: notifystore.Collection})
	require.NoError(t, err)
	require.Equal(t, int64(4), count)

	notifications, total, err := notifystore.List(ctx, 2, 2, nil)
	require.NoError(t, err)
	require.Equal(t, int64(4), total)
	require.Len(t, notifications, 2)
	require.Greater(t, notifications[0].ID, notifications[1].ID)

	warning := int(model.NotificationWarning)
	notifications, total, err = notifystore.List(ctx, 1, 10, &warning)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, notifications, 1)
}

func TestNotificationDeleteAll(t *testing.T) {
	_, client, _ := newStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		require.NoError(t, notifystore.Create(ctx, &model.Notification{Title: "clear"}))
	}
	require.NoError(t, notifystore.DeleteAll(ctx))
	count, err := client.Count(ctx, storageapi.Query{Collection: notifystore.Collection})
	require.NoError(t, err)
	require.Zero(t, count)
	page, err := client.List(ctx, storageapi.Query{Collection: notifystore.Collection})
	require.NoError(t, err)
	require.Empty(t, page.Records)
}

func TestChannelProviderReadsConfigWithSecretsGrant(t *testing.T) {
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "channel-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	broker, _, db := newStore(t)
	email := &model.ExternalNotify{
		Type: "email", Language: "en", Description: "mail", Enabled: true,
		Config: map[string]string{"smtp_password": "secret"},
	}
	require.NoError(t, db.Create(email).Error)
	require.NoError(t, db.Create(&model.ExternalNotify{
		Type: "teams", Language: "en", Enabled: false, Config: map[string]string{},
	}).Error)

	channels, total, err := notifystore.ListChannels(context.Background(), 1, 10, notifystore.ChannelFilters{Type: "email"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, channels, 1)
	require.Equal(t, "secret", channels[0].Config["smtp_password"])

	channel, err := notifystore.GetChannel(context.Background(), email.ID)
	require.NoError(t, err)
	require.Equal(t, "mail", channel.Description)
	require.Equal(t, "secret", channel.Config["smtp_password"])

	// A consumer without the secrets grant does not see the configuration.
	broker.Grant("plain", notifystore.ChannelCollection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), notifystore.ChannelCollection, itoa(email.ID))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestEnabledChannelsForDelivery(t *testing.T) {
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "delivery-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	_, _, db := newStore(t)
	email := &model.ExternalNotify{
		Type: "email", Language: "en", Enabled: true,
		Config: map[string]string{"smtp_password": "secret"},
	}
	disabled := &model.ExternalNotify{Type: "teams", Language: "en", Enabled: false}
	require.NoError(t, db.Create(email).Error)
	require.NoError(t, db.Create(disabled).Error)
	// GORM's default:1 tag turns the zero value into true on create.
	require.NoError(t, db.Model(disabled).Update("enabled", false).Error)

	channels, err := notifystore.EnabledChannels(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, channels, 1)
	require.Equal(t, email.ID, channels[0].ID)
	require.Equal(t, "secret", channels[0].Config["smtp_password"])

	selected, err := notifystore.EnabledChannels(context.Background(), []uint64{email.ID})
	require.NoError(t, err)
	require.Len(t, selected, 1)

	none, err := notifystore.EnabledChannels(context.Background(), []uint64{disabled.ID})
	require.NoError(t, err)
	require.Empty(t, none)

	notifystore.Disable()
	_, err = notifystore.EnabledChannels(context.Background(), nil)
	require.ErrorIs(t, err, notifystore.ErrDisabled)
}

func TestChannelProviderVersionedWrites(t *testing.T) {
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "channel-write-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	broker, _, _ := newStore(t)
	broker.Grant("writer", notifystore.ChannelCollection)
	broker.GrantSecrets("writer")
	writer, err := broker.Client("writer", nil)
	require.NoError(t, err)
	ctx := context.Background()

	created, err := writer.Put(ctx, storageapi.Record{
		Collection: notifystore.ChannelCollection,
		Data:       json.RawMessage(`{"type":"email","language":"en","enabled":true,"description":"mail"}`),
		Secrets:    json.RawMessage(`{"smtp_password":"secret"}`),
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), created.Version)
	require.NotEmpty(t, created.ID)

	got, err := writer.Get(ctx, notifystore.ChannelCollection, created.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), got.Version)
	require.JSONEq(t, `{"smtp_password":"secret"}`, string(got.Secrets))

	got.Data = json.RawMessage(`{"type":"email","language":"en","enabled":false,"description":"updated"}`)
	got.Secrets = json.RawMessage(`{"smtp_password":"new-secret"}`)
	updated, err := writer.Put(ctx, got)
	require.NoError(t, err)
	require.Equal(t, uint64(2), updated.Version)
	channel, err := notifystore.GetChannel(ctx, mustUint64(t, created.ID))
	require.NoError(t, err)
	require.Equal(t, "updated", channel.Description)
	require.False(t, channel.Enabled)

	// A stale update is rejected.
	got.Version = 1
	_, err = writer.Put(ctx, got)
	require.Error(t, err)

	// Configuration writes require the secrets grant.
	broker.Grant("plain-writer", notifystore.ChannelCollection)
	plain, err := broker.Client("plain-writer", nil)
	require.NoError(t, err)
	_, err = plain.Put(ctx, storageapi.Record{
		Collection: notifystore.ChannelCollection,
		Data:       json.RawMessage(`{"type":"teams","language":"en"}`),
		Secrets:    json.RawMessage(`{"token":"x"}`),
	})
	require.Error(t, err)

	// Delete supports a version guard.
	stale := uint64(1)
	require.Error(t, writer.Delete(ctx, notifystore.ChannelCollection, created.ID, &stale))
	require.NoError(t, writer.Delete(ctx, notifystore.ChannelCollection, created.ID, nil))
	_, err = notifystore.GetChannel(ctx, mustUint64(t, created.ID))
	require.Error(t, err)
}

func mustUint64(t *testing.T, value string) uint64 {
	t.Helper()
	parsed, err := strconv.ParseUint(value, 10, 64)
	require.NoError(t, err)
	return parsed
}
