package external_notify

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestChannelCreateModifyThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "channel-api-key"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.ExternalNotify{}))
	broker := storage.NewBroker()
	require.NoError(t, notifystore.Initialize(db, broker))
	t.Cleanup(notifystore.Disable)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/external_notifies", createChannel)
	router.POST("/external_notifies/:id", modifyChannel)

	createBody := `{"type":"email","language":"en","config":{"smtp_password":"first"},"enabled":true}`
	request := httptest.NewRequest(http.MethodPost, "/external_notifies", bytes.NewBufferString(createBody))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var created model.ExternalNotify
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &created))
	require.NotZero(t, created.ID)
	require.True(t, created.Enabled)

	stored, err := notifystore.GetChannel(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "first", stored.Config["smtp_password"])

	modifyBody := `{"description":"updated","config":{"smtp_password":"second"},"enabled":false}`
	request = httptest.NewRequest(http.MethodPost, "/external_notifies/"+strconv.FormatUint(created.ID, 10), bytes.NewBufferString(modifyBody))
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	stored, err = notifystore.GetChannel(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "updated", stored.Description)
	require.False(t, stored.Enabled)
	require.Equal(t, "second", stored.Config["smtp_password"])
	require.Equal(t, uint64(2), stored.Version)
}
