package backupstore_test

import (
	"context"
	"testing"

	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// TestBootstrapRegistersTheCoreProvider proves the kernel bootstrap registers
// the auto-backup provider on the process-wide broker without a migration. The
// cron runner and the runtime-node fallback read through it even when the
// backup controller artifact is disabled or removed.
func TestBootstrapRegistersTheCoreProvider(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AutoBackup{}))
	model.Use(db)
	t.Cleanup(func() {
		backupstore.Disable()
		model.Use(nil)
	})

	require.NoError(t, backupstore.Bootstrap())

	job := &model.AutoBackup{
		Name: "core-bootstrap", BackupType: model.BackupTypeNginxAndNginxUI,
		StorageType: model.StorageTypeLocal, StoragePath: "/backup",
		CronExpression: "0 0 * * *", Enabled: true,
	}
	require.NoError(t, db.Create(job).Error)

	jobs, total, err := backupstore.List(context.Background(), 1, 10, backupstore.Filters{})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, jobs, 1)
	require.Equal(t, job.Name, jobs[0].Name)
}

// TestBootstrapRequiresADatabase keeps the kernel warning path honest: a boot
// without a database reports ErrUnavailable instead of panicking.
func TestBootstrapRequiresADatabase(t *testing.T) {
	model.Use(nil)
	t.Cleanup(func() { model.Use(nil) })
	require.ErrorIs(t, backupstore.Bootstrap(), backupstore.ErrUnavailable)
}
