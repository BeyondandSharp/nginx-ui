package agentnode_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	agentapi "github.com/0xJacky/Nginx-UI/api/agent"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func setupAgentInfoTest(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalCrypto := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "agentnode-info-test-root"
	settings.NodeSettings.InstanceID = "33333333-3333-4333-8333-333333333333"
	agentnode.ResetInfoCache()
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.InstanceID = originalInstanceID
		agentnode.ResetInfoCache()
		model.Use(nil)
	})

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}))
	model.Use(database)
	query.SetDefault(database)
	return database
}

func newAgentInfoNode(t *testing.T, database *gorm.DB, targetURL string) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             "agent",
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("agentnode-info-test-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

func newAgentInfoContext(t *testing.T) *gin.Context {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/test", nil)
	return c
}

const standaloneAgentInfoJSON = `{
	"agent_mode": true,
	"agent_protocol": 2,
	"version": "v-test",
	"capabilities": ["analytic","nginx","config","files","sites","probe","cert_sync","self_check","logs","upgrade","restore"],
	"conf_dir": "/srv/nginx",
	"log_defaults": {"access": "/var/log/nginx/access.log", "error": "/var/log/nginx/error.log", "prefix": "/srv/nginx"}
}`

func serveAgentInfo(t *testing.T, database *gorm.DB, nodeID uint64) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	agentapi.InitRouter(router.Group("/api"))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/agent/info?node_id="+strconv.FormatUint(nodeID, 10), nil)
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestControllerAgentInfoMapsStandaloneCapabilities(t *testing.T) {
	database := setupAgentInfoTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(standaloneAgentInfoJSON))
	}))
	node := newAgentInfoNode(t, database, server.URL)

	recorder := serveAgentInfo(t, database, node.ID)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var info agentapi.Info
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &info))
	assert.Equal(t, []string{
		"analytic", "nginx", "config", "sites", "upstream", "self_check", "acme", "logs", "restore", "upgrade",
	}, info.Capabilities)
	assert.Equal(t, "v-test", info.Version)
	assert.Equal(t, "/srv/nginx", info.ConfDir)
	require.NotNil(t, info.LogDefaults)
	assert.Equal(t, "/srv/nginx", info.LogDefaults.Prefix)

	// The successful lookup is cached for the node proxy: closing the agent now
	// must not change the classification.
	server.Close()
	cached, err := agentnode.InfoFor(newAgentInfoContext(t), node)
	require.NoError(t, err)
	assert.True(t, agentnode.IsStandaloneAgent(cached))
	assert.Equal(t, "/srv/nginx", cached.ConfDir)
}

func TestControllerAgentInfoKeepsLegacyCapabilities(t *testing.T) {
	database := setupAgentInfoTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"agent_mode":true,"agent_protocol":1,"version":"v-legacy","capabilities":["nginx","sites"]}`))
	}))
	t.Cleanup(server.Close)
	node := newAgentInfoNode(t, database, server.URL)

	recorder := serveAgentInfo(t, database, node.ID)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var info agentapi.Info
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &info))
	assert.Equal(t, []string{"nginx", "sites"}, info.Capabilities)
}

func TestCertSyncStatusRequiresNodeID(t *testing.T) {
	router := gin.New()
	agentapi.InitRouter(router.Group("/api"))

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/agent/cert_sync/status", nil))
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "node_id")
}
