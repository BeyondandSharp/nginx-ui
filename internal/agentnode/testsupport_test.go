package agentnode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// resetDispatchRegistry clears the dispatch table between tests, which share
// one process.
func resetDispatchRegistry() {
	registry.Lock()
	registry.entries = make(map[Key]Entry)
	registry.Unlock()
}

// withTestSettings sets the secrets the node credential helpers need and
// restores the global state afterwards.
func withTestSettings(t *testing.T) {
	t.Helper()
	originalCrypto := settings.CryptoSettings.Secret
	originalNodeSecret := settings.NodeSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "agentnode-test-root-secret"
	settings.NodeSettings.Secret = "agentnode-test-node-secret"
	settings.NodeSettings.InstanceID = "11111111-1111-4111-8111-111111111111"
	ResetInfoCache()
	ResetNodeOSCache()
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.Secret = originalNodeSecret
		settings.NodeSettings.InstanceID = originalInstanceID
		ResetInfoCache()
		ResetNodeOSCache()
		model.Use(nil)
	})
}

// newTestDB opens an in-memory database with the models this package uses.
func newTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(
		&model.Node{},
		&model.AgentSiteMeta{},
		&model.AgentUpstreamSocket{},
	))
	model.Use(database)
	query.SetDefault(database)
	return database
}

// newTestAgentNode stores a legacy-authenticated node that points at url.
func newTestAgentNode(t *testing.T, database *gorm.DB, name, targetURL string) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             name,
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("agent-test-node-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

// reloadNode reads the node again so the test sees UpdatedAt changes.
func reloadNode(t *testing.T, database *gorm.DB, node *model.Node) *model.Node {
	t.Helper()
	var current model.Node
	require.NoError(t, database.First(&current, node.ID).Error)
	return &current
}

// newTestContext returns a Gin context backed by request for InfoFor calls.
func newTestContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/test", nil)
	return c
}

// testContextWithDeadline is a context for direct (non-HTTP) calls.
func testContextWithDeadline(t *testing.T) context.Context {
	t.Helper()
	return context.Background()
}
