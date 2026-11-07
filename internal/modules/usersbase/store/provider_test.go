package usersbasestore_test

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	usersbasestore "github.com/0xJacky/Nginx-UI/internal/modules/usersbase/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newStore(t *testing.T) (*storage.Broker, *gorm.DB) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Passkey{}))
	broker := storage.NewBroker()
	require.NoError(t, usersbasestore.Initialize(db, broker))
	return broker, db
}

func TestUserListFiltersAndNoCredentials(t *testing.T) {
	broker, db := newStore(t)
	admin := &model.User{Name: "admin", Password: "hash", Status: true, MFARequired: true, Language: "en"}
	viewer := &model.User{Name: "viewer", Password: "hash", Status: true, Language: "zh"}
	require.NoError(t, db.Create(admin).Error)
	require.NoError(t, db.Create(viewer).Error)

	users, total, err := usersbasestore.List(context.Background(), 1, 10, usersbasestore.Filters{NameLike: "adm"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, users, 1)
	require.Equal(t, "admin", users[0].Name)
	require.True(t, users[0].MFARequired)
	require.Empty(t, users[0].Password)

	got, err := usersbasestore.Get(context.Background(), admin.ID)
	require.NoError(t, err)
	require.Equal(t, "admin", got.Name)
	require.Empty(t, got.Password)

	broker.Grant("plain", usersbasestore.Collection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), usersbasestore.Collection, strconv.FormatUint(admin.ID, 10))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
	require.NotContains(t, string(record.Data), "hash")
	require.NotContains(t, string(record.Data), "password")
}

func TestUserProviderDisable(t *testing.T) {
	_, _ = newStore(t)
	usersbasestore.Disable()
	_, _, err := usersbasestore.List(context.Background(), 1, 10, usersbasestore.Filters{})
	require.ErrorIs(t, err, usersbasestore.ErrDisabled)
}
