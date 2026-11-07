package logcollect

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// useLogCollectTestDB opens an isolated database for the collection tests.
func useLogCollectTestDB(t *testing.T, models ...any) *gorm.DB {
	t.Helper()
	// Keep the module-state lookup on a fresh root so the collection job is
	// enabled regardless of the host's real plugin directory.
	t.Setenv("NGINX_UI_PLUGINS_DIR", t.TempDir())

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(models...))

	model.Use(db)
	query.Use(db)
	query.SetDefault(db)

	return db
}
