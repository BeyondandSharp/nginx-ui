package backupmodule

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAutoBackupCreateModifyThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AutoBackup{}))
	broker := storage.NewBroker()
	require.NoError(t, backupstore.Initialize(db, broker))
	t.Cleanup(backupstore.Disable)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/auto_backup", CreateAutoBackup)
	router.POST("/auto_backup/:id", ModifyAutoBackup)

	storagePath := t.TempDir()
	previousGranted := settings.BackupSettings.GrantedAccessPath
	settings.BackupSettings.GrantedAccessPath = []string{storagePath}
	t.Cleanup(func() { settings.BackupSettings.GrantedAccessPath = previousGranted })
	body := fmt.Sprintf(`{"name":"daily","backup_type":"nginx_and_nginx_ui","storage_type":"local","storage_path":%q,"cron_expression":"0 0 * * *","enabled":false}`, storagePath)
	request := httptest.NewRequest(http.MethodPost, "/auto_backup", bytes.NewBufferString(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var created model.AutoBackup
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &created))
	require.NotZero(t, created.ID)
	require.False(t, created.Enabled)

	modifyBody := `{"name":"weekly","retention_count":3}`
	request = httptest.NewRequest(http.MethodPost, "/auto_backup/"+fmt.Sprint(created.ID), bytes.NewBufferString(modifyBody))
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	updated, err := backupstore.Get(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "weekly", updated.Name)
	require.Equal(t, 3, updated.RetentionCount)
	require.Equal(t, uint64(2), updated.Version)
}
