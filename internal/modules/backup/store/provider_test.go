package backupstore_test

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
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
	settings.CryptoSettings.Secret = "backup-test-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AutoBackup{}))
	broker := storage.NewBroker()
	require.NoError(t, backupstore.Initialize(db, broker))
	return broker, db
}

func TestAutoBackupListFiltersAndSecrets(t *testing.T) {
	broker, db := newStore(t)
	enabled := true
	daily := &model.AutoBackup{
		Name: "daily", BackupType: model.BackupTypeNginxAndNginxUI, StorageType: model.StorageTypeS3,
		StoragePath: "/backup", CronExpression: "0 0 * * *", Enabled: enabled,
		S3Endpoint: "https://s3.example", S3AccessKeyID: "access", S3SecretAccessKey: "secret",
	}
	weekly := &model.AutoBackup{
		Name: "weekly", BackupType: model.BackupTypeNginxAndNginxUI, StorageType: model.StorageTypeLocal,
		StoragePath: "/backup", CronExpression: "0 0 * * 0", Enabled: true,
	}
	require.NoError(t, db.Create(daily).Error)
	require.NoError(t, db.Create(weekly).Error)

	jobs, total, err := backupstore.List(context.Background(), 1, 10, backupstore.Filters{NameLike: "dai"})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, jobs, 1)
	require.Equal(t, "daily", jobs[0].Name)
	require.Equal(t, "access", jobs[0].S3AccessKeyID)
	require.Equal(t, "secret", jobs[0].S3SecretAccessKey)

	got, err := backupstore.Get(context.Background(), daily.ID)
	require.NoError(t, err)
	require.Equal(t, "secret", got.S3SecretAccessKey)

	// A consumer without the secrets grant sees no S3 credentials.
	broker.Grant("plain", backupstore.Collection)
	plain, err := broker.Client("plain", nil)
	require.NoError(t, err)
	record, err := plain.Get(context.Background(), backupstore.Collection,
		strconv.FormatUint(daily.ID, 10))
	require.NoError(t, err)
	require.Nil(t, record.Secrets)
}

func TestAutoBackupDisable(t *testing.T) {
	_, _ = newStore(t)
	backupstore.Disable()
	_, _, err := backupstore.List(context.Background(), 1, 10, backupstore.Filters{})
	require.ErrorIs(t, err, backupstore.ErrDisabled)
}
