package agent

import (
	cryptosha256 "crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cert"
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

func setupCertSyncStatusDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalDatabase := model.UseDB()
	originalCrypto := settings.CryptoSettings.Secret
	originalInstance := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "cert-sync-status-test-root"
	settings.NodeSettings.InstanceID = "66666666-6666-4666-8666-666666666666"
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.InstanceID = originalInstance
		model.Use(originalDatabase)
	})

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Node{},
		&model.NodeCredential{},
		&model.Cert{},
		&model.Site{},
		&model.Stream{},
		&model.Namespace{},
		&model.Notification{},
	))
	model.Use(db)
	query.SetDefault(db)
	return db
}

// newCertSyncStatusNode creates the node the status handler reads with the
// controller credential.
func newCertSyncStatusNode(t *testing.T, db *gorm.DB, targetURL string) *model.Node {
	t.Helper()

	var count int64
	require.NoError(t, db.Model(&model.Node{}).Count(&count).Error)
	id := uint64(count) + 1
	encrypted, err := nodeauth.EncryptPrivateCredential(nodeauth.LegacyCredentialPurpose(id), []byte("node-secret"))
	require.NoError(t, err)
	node := &model.Node{
		Model:                 model.Model{ID: id},
		Name:                  "router",
		URL:                   targetURL,
		Enabled:               true,
		AuthMethod:            model.NodeAuthMethodLegacy,
		EncryptedLegacySecret: encrypted,
	}
	require.NoError(t, db.Create(node).Error)
	return node
}

// createControllerCert creates a certificate record with a controller copy on
// disk and returns it together with the paths.
func createControllerCert(t *testing.T, db *gorm.DB, nodeID uint64, certContent, keyContent string) (*model.Cert, string, string) {
	t.Helper()
	dir := t.TempDir()
	certPath := filepath.Join(dir, "fullchain.cer")
	keyPath := filepath.Join(dir, "private.key")
	require.NoError(t, os.WriteFile(certPath, []byte(certContent), 0o644))
	require.NoError(t, os.WriteFile(keyPath, []byte(keyContent), 0o600))

	record := &model.Cert{
		Name:                  "example.com",
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		SyncNodeIds:           []uint64{nodeID},
	}
	require.NoError(t, db.Create(record).Error)
	return record, certPath, keyPath
}

func sha256Of(value string) string {
	sum := cryptosha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func serveCertSyncStatus(t *testing.T, nodeID, certID uint64) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.GET("/api/agent/cert_sync/status", GetCertSyncStatus)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(
		http.MethodGet,
		fmt.Sprintf("/api/agent/cert_sync/status?node_id=%d&cert_id=%d", nodeID, certID),
		nil,
	))
	return rec
}

// statusAnswer is the JSON body of one fake agent GET /api/cert_sync.
func statusAnswer(records []cert.AgentCertRecord) string {
	payload, _ := json.Marshal(cert.AgentCertRecords{Records: records})
	return string(payload)
}

func TestCertSyncStatusStates(t *testing.T) {
	t.Run("synced", func(t *testing.T) {
		db := setupCertSyncStatusDB(t)
		certModel, certPath, keyPath := createControllerCert(t, db, 1, "controller cert", "controller key")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A handler runs on the server goroutine, so it must not call
			// require.FailNow; assert reports the failure and continues.
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/api/cert_sync", r.URL.Path)
			_, _ = w.Write([]byte(statusAnswer([]cert.AgentCertRecord{{
				ID: 3, Name: "example.com", KeyType: "EC256",
				SSLCertificatePath: certPath, SSLCertificateKeyPath: keyPath,
				CertSHA256: sha256Of("controller cert"), KeySHA256: sha256Of("controller key"),
				CertExists: true, KeyExists: true,
			}})))
		}))
		t.Cleanup(server.Close)
		node := newCertSyncStatusNode(t, db, server.URL)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Save(certModel).Error)

		rec := serveCertSyncStatus(t, node.ID, certModel.ID)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var status cert.CertSyncStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
		assert.Equal(t, cert.CertSyncStateSynced, status.State)
		require.NotNil(t, status.Agent)
		assert.Equal(t, uint64(3), status.Agent.RecordID)
		assert.Zero(t, status.UnmanagedCount)
	})

	t.Run("drift", func(t *testing.T) {
		db := setupCertSyncStatusDB(t)
		certModel, certPath, keyPath := createControllerCert(t, db, 1, "controller cert", "controller key")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(statusAnswer([]cert.AgentCertRecord{{
				ID: 3, Name: "example.com", KeyType: "EC256",
				SSLCertificatePath: certPath, SSLCertificateKeyPath: keyPath,
				CertSHA256: sha256Of("older cert"), KeySHA256: sha256Of("controller key"),
				CertExists: true, KeyExists: true,
			}})))
		}))
		t.Cleanup(server.Close)
		node := newCertSyncStatusNode(t, db, server.URL)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Save(certModel).Error)

		rec := serveCertSyncStatus(t, node.ID, certModel.ID)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var status cert.CertSyncStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
		assert.Equal(t, cert.CertSyncStateDrift, status.State)
		require.NotNil(t, status.Controller)
		assert.Equal(t, sha256Of("controller cert"), status.Controller.CertSHA256)
	})

	t.Run("missing", func(t *testing.T) {
		db := setupCertSyncStatusDB(t)
		certModel, _, _ := createControllerCert(t, db, 1, "controller cert", "controller key")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(statusAnswer(nil)))
		}))
		t.Cleanup(server.Close)
		node := newCertSyncStatusNode(t, db, server.URL)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Save(certModel).Error)

		rec := serveCertSyncStatus(t, node.ID, certModel.ID)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var status cert.CertSyncStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
		assert.Equal(t, cert.CertSyncStateMissing, status.State)
		assert.Nil(t, status.Agent)
	})

	t.Run("unmanaged", func(t *testing.T) {
		db := setupCertSyncStatusDB(t)
		certModel, certPath, keyPath := createControllerCert(t, db, 1, "controller cert", "controller key")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(statusAnswer([]cert.AgentCertRecord{{
				ID: 4, Name: "hand-placed", KeyType: "EC256",
				SSLCertificatePath: certPath, SSLCertificateKeyPath: keyPath,
				CertSHA256: sha256Of("controller cert"), KeySHA256: sha256Of("controller key"),
				CertExists: true, KeyExists: true,
			}})))
		}))
		t.Cleanup(server.Close)
		node := newCertSyncStatusNode(t, db, server.URL)
		certModel.SyncNodeIds = nil
		require.NoError(t, db.Save(certModel).Error)

		rec := serveCertSyncStatus(t, node.ID, certModel.ID)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var status cert.CertSyncStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
		assert.Equal(t, cert.CertSyncStateUnmanaged, status.State)
		assert.Equal(t, 1, status.UnmanagedCount, "the node record is not managed for this node")
	})

	t.Run("offline", func(t *testing.T) {
		db := setupCertSyncStatusDB(t)
		certModel, _, _ := createControllerCert(t, db, 1, "controller cert", "controller key")

		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		server.Close()

		node := newCertSyncStatusNode(t, db, server.URL)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Save(certModel).Error)

		rec := serveCertSyncStatus(t, node.ID, certModel.ID)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())

		var status cert.CertSyncStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
		assert.Equal(t, cert.CertSyncStateOffline, status.State)
		assert.NotEmpty(t, status.Message)
	})
}

func serveCertSyncResync(t *testing.T, nodeID, certID uint64) *httptest.ResponseRecorder {
	t.Helper()
	router := gin.New()
	router.POST("/api/agent/cert_sync/resync", PostCertSyncResync)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf("/api/agent/cert_sync/resync?node_id=%d&cert_id=%d", nodeID, certID),
		nil,
	))
	return rec
}

func TestPostCertSyncResyncPushesTheControllerCopy(t *testing.T) {
	db := setupCertSyncStatusDB(t)
	certModel, _, _ := createControllerCert(t, db, 1, "controller cert", "controller key")

	var pushed int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPut, r.Method)
		assert.Equal(t, "/api/cert_sync", r.URL.Path)
		pushed++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":"ok","id":11}`))
	}))
	t.Cleanup(server.Close)

	node := newCertSyncStatusNode(t, db, server.URL)
	certModel.SyncNodeIds = []uint64{node.ID}
	require.NoError(t, db.Save(certModel).Error)

	rec := serveCertSyncResync(t, node.ID, certModel.ID)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, pushed)

	var response struct {
		RemoteCertificateID uint64 `json:"remote_certificate_id"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.Equal(t, uint64(11), response.RemoteCertificateID)
}

func TestPostCertSyncResyncRefusesAnUnmanagedCertificate(t *testing.T) {
	db := setupCertSyncStatusDB(t)
	certModel, _, _ := createControllerCert(t, db, 1, "controller cert", "controller key")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the node must not be called for an unmanaged certificate")
	}))
	t.Cleanup(server.Close)

	node := newCertSyncStatusNode(t, db, server.URL)
	certModel.SyncNodeIds = []uint64{node.ID + 1}
	require.NoError(t, db.Save(certModel).Error)

	rec := serveCertSyncResync(t, node.ID, certModel.ID)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

func TestCertSyncStatusRejectsMissingParameters(t *testing.T) {
	setupCertSyncStatusDB(t)

	router := gin.New()
	router.GET("/api/agent/cert_sync/status", GetCertSyncStatus)
	for _, target := range []string{
		"/api/agent/cert_sync/status",
		"/api/agent/cert_sync/status?node_id=1",
		"/api/agent/cert_sync/status?node_id=bad&cert_id=2",
		"/api/agent/cert_sync/status?node_id=1&cert_id=999",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		assert.NotEqual(t, http.StatusOK, rec.Code, target)
	}
}
