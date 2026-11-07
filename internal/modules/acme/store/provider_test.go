package acmestore_test

import (
	"context"
	"math/big"
	"path/filepath"
	"strconv"
	"testing"

	acmestore "github.com/0xJacky/Nginx-UI/internal/modules/acme/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newStore(t *testing.T) (*storage.Broker, *gorm.DB) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "acme-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AcmeUser{}))
	broker := storage.NewBroker()
	require.NoError(t, acmestore.Initialize(db, broker))
	return broker, db
}

func TestAcmeAccountListFiltersAndSecrets(t *testing.T) {
	broker, db := newStore(t)
	user := &model.AcmeUser{
		Name: "primary", Email: "primary@example.com", CADir: "https://acme.example/dir",
		EABKeyID: "kid", EABHMACKey: "hmac",
		Key: model.PrivateKey{X: big.NewInt(11), Y: big.NewInt(22), D: big.NewInt(33)},
	}
	other := &model.AcmeUser{Name: "other", Email: "other@example.com", CADir: "https://acme.example/dir"}
	require.NoError(t, db.Create(user).Error)
	require.NoError(t, db.Create(other).Error)

	users, total, err := acmestore.List(context.Background(), 1, 10, acmestore.Filters{NameLike: "prim"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, users, 1)
	require.Equal(t, "primary", users[0].Name)
	require.Equal(t, "33", users[0].Key.D.String())
	require.Equal(t, "hmac", users[0].EABHMACKey)

	byEmail, total, err := acmestore.List(context.Background(), 1, 10, acmestore.Filters{EmailLike: "other@"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, "other", byEmail[0].Name)

	got, err := acmestore.Get(context.Background(), user.ID)
	require.NoError(t, err)
	require.Equal(t, "hmac", got.EABHMACKey)

	broker.Grant("plain", acmestore.Collection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), acmestore.Collection, strconv.FormatUint(user.ID, 10))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestAcmeAccountProviderDisable(t *testing.T) {
	_, _ = newStore(t)
	acmestore.Disable()
	_, _, err := acmestore.List(context.Background(), 1, 10, acmestore.Filters{})
	require.ErrorIs(t, err, acmestore.ErrDisabled)
}
