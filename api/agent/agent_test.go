package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func withAgentMode(t *testing.T, enabled bool) {
	t.Helper()
	original := agentmode.Enabled()
	t.Cleanup(func() {
		if original {
			agentmode.Enable()
			return
		}
		agentmode.Disable()
	})
	if enabled {
		agentmode.Enable()
		return
	}
	agentmode.Disable()
}

func getAgentInfo(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/agent/info", GetInfo)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestGetInfoOnAgentReportsCapabilities(t *testing.T) {
	withAgentMode(t, true)

	recorder := getAgentInfo(t, "/api/agent/info")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var info Info
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &info))
	assert.True(t, info.AgentMode)
	assert.Equal(t, agentmode.Protocol, info.AgentProtocol)
	assert.Equal(t, agentmode.Capabilities(), info.Capabilities)
}

func TestGetInfoOnControllerReportsControllerMode(t *testing.T) {
	withAgentMode(t, false)

	recorder := getAgentInfo(t, "/api/agent/info?node_id=0")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var info Info
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &info))
	assert.False(t, info.AgentMode)
	assert.Equal(t, agentmode.Protocol, info.AgentProtocol)
	assert.Nil(t, info.Capabilities)
	assert.Contains(t, recorder.Body.String(), `"capabilities":null`)
}

func TestGetInfoRejectsInvalidNodeID(t *testing.T) {
	withAgentMode(t, false)

	recorder := getAgentInfo(t, "/api/agent/info?node_id=not-a-number")
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
}

// TestGetInfoRelaysRemoteAgentInfo keeps the controller side honest: the
// handler authenticates with the stored node credential and relays the JSON
// the agent answered.
func TestGetInfoRelaysRemoteAgentInfo(t *testing.T) {
	withAgentMode(t, false)

	originalDatabase := model.UseDB()
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	t.Cleanup(func() {
		model.Use(originalDatabase)
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NodeSettings.InstanceID = originalInstanceID
	})
	settings.CryptoSettings.Secret = "agent-info-test-root"
	settings.NodeSettings.InstanceID = "22222222-2222-4222-8222-222222222222"

	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "agent-info.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}))
	model.Use(database)
	query.SetDefault(database)

	const nodeSecret = "agent-info-test-node-secret"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/info" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Node-Secret") != nodeSecret {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"agent_mode":true,"agent_protocol":1,"version":"v-test","capabilities":["nginx","settings"]}`)
	}))
	t.Cleanup(remote.Close)

	node := &model.Node{
		Name:             "agent",
		URL:              remote.URL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encryptedSecret, err := nodeauth.EncryptPrivateCredential(nodeauth.LegacyCredentialPurpose(node.ID), []byte(nodeSecret))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encryptedSecret).Error)

	recorder := getAgentInfo(t, "/api/agent/info?node_id="+strconv.FormatUint(node.ID, 10))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var info Info
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &info))
	assert.True(t, info.AgentMode)
	assert.Equal(t, 1, info.AgentProtocol)
	assert.Equal(t, "v-test", info.Version)
	assert.Equal(t, []string{"nginx", "settings"}, info.Capabilities)
}
