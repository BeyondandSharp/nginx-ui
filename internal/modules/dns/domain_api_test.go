package dnsmodule

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	dnsstore "github.com/0xJacky/Nginx-UI/internal/modules/dns/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestDomainCreateUpdateDeleteThroughProvider(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.DnsCredential{}, &model.DnsDomain{}))
	broker := storage.NewBroker()
	require.NoError(t, dnsstore.Initialize(db, broker))
	previousDB := model.UseDB()
	previousQuery := *query.Q
	model.Use(db)
	query.Init(db)
	t.Cleanup(func() {
		dnsstore.Disable()
		model.Use(previousDB)
		*query.Q = previousQuery
	})

	credential := &model.DnsCredential{Name: "cf", Provider: "cloudflare", ProviderCode: "cloudflare"}
	require.NoError(t, db.Create(credential).Error)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/domains", CreateDomain)
	router.POST("/domains/:id", UpdateDomain)
	router.DELETE("/domains/:id", DeleteDomain)

	createBody := fmt.Sprintf(`{"domain":"Example.COM","description":" primary ","dns_credential_id":%d}`, credential.ID)
	request := httptest.NewRequest(http.MethodPost, "/domains", bytes.NewBufferString(createBody))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var created model.DnsDomain
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &created))
	require.Equal(t, "example.com", created.Domain)
	require.Equal(t, "primary", created.Description)
	storedAfterCreate, err := dnsstore.Get(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), storedAfterCreate.Version)

	updateBody := fmt.Sprintf(`{"domain":"example.com","description":"updated","dns_credential_id":%d}`, credential.ID)
	request = httptest.NewRequest(http.MethodPost, "/domains/"+fmt.Sprint(created.ID), bytes.NewBufferString(updateBody))
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	updated, err := dnsstore.Get(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "updated", updated.Description)
	require.Equal(t, uint64(2), updated.Version)

	request = httptest.NewRequest(http.MethodDelete, "/domains/"+fmt.Sprint(created.ID), nil)
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())
	_, err = dnsstore.Get(context.Background(), created.ID)
	require.Error(t, err)
}
