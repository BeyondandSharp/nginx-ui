package certificate

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// setupAgentCertAPI prepares a database and the cosy model metadata the list
// handler needs, mirroring the setup of the certificate list tests.
func setupAgentCertAPI(t *testing.T) *gorm.DB {
	t.Helper()

	gin.SetMode(gin.TestMode)
	cosyModel.ClearCollection()
	cosy.RegisterModels(model.Cert{}, model.DnsCredential{})
	db := cosy.InitDB(sqlite.Open(testdb.DSN(t)))
	require.NoError(t, db.AutoMigrate(
		&model.Cert{},
		&model.DnsCredential{},
		&model.Node{},
		&model.NodeCredential{},
		&model.Site{},
		&model.Stream{},
		&model.Namespace{},
		&model.Notification{},
	))
	model.Use(db)
	query.SetDefault(db)

	previousPageSize := cosySettings.AppSettings.PageSize
	cosySettings.AppSettings.PageSize = 20
	t.Cleanup(func() {
		cosySettings.AppSettings.PageSize = previousPageSize
		model.Use(nil)
	})
	return db
}

// withSelectedNode mimics the node proxy: it puts the node in the context
// before the handler runs.
func withSelectedNode(node *model.Node) gin.HandlerFunc {
	return func(c *gin.Context) {
		if node != nil {
			c.Set(agentnode.NodeContextKey, node)
		}
		c.Next()
	}
}

type agentCertListRow struct {
	ID   uint64 `json:"id"`
	Name string `json:"name"`
}

type agentCertListResponse struct {
	Data       []agentCertListRow `json:"data"`
	Counts     *CertListCounts    `json:"counts"`
	Pagination struct {
		Total int64 `json:"total"`
	} `json:"pagination"`
}

func serveCertList(t *testing.T, node *model.Node, target string) agentCertListResponse {
	t.Helper()
	router := gin.New()
	router.Use(withSelectedNode(node))
	router.GET("/certs", GetCertList)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/certs"+target, nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var response agentCertListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	return response
}

func TestCertListScopeByNode(t *testing.T) {
	db := setupAgentCertAPI(t)

	confDir := t.TempDir()
	previousConfigDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = confDir
	t.Cleanup(func() { settings.NginxSettings.ConfigDir = previousConfigDir })

	const nodeID uint64 = 7
	node := &model.Node{Model: model.Model{ID: nodeID}, Name: "router"}

	records := map[string]*model.Cert{
		"delegated": {Name: "delegated", DelegatedNodeID: nodeID},
		"synced":    {Name: "synced", SyncNodeIds: []uint64{nodeID}},
		"referenced": {
			Name:               "referenced",
			SSLCertificatePath: filepath.Join(confDir, "ssl/referenced/fullchain.cer"),
		},
		"unrelated": {Name: "unrelated", SyncNodeIds: []uint64{99}},
		"plain":     {Name: "plain"},
	}
	for _, record := range records {
		require.NoError(t, db.Create(record).Error)
	}

	// A site of the controller loads the referenced certificate and is synced
	// to the node, which makes the certificate part of the node scope.
	sitePath := filepath.Join(confDir, "sites-enabled/referenced")
	require.NoError(t, os.MkdirAll(filepath.Dir(sitePath), 0o755))
	require.NoError(t, os.WriteFile(sitePath, []byte(`server {
    listen 443 ssl;
    ssl_certificate ssl/referenced/fullchain.cer;
    ssl_certificate_key ssl/referenced/private.key;
}
`), 0o644))
	require.NoError(t, db.Create(&model.Site{Path: sitePath, SyncNodeIDs: []uint64{nodeID}}).Error)

	scoped := serveCertList(t, node, "?scope=node&with_counts=1")
	names := map[string]bool{}
	for _, row := range scoped.Data {
		names[row.Name] = true
	}
	assert.Equal(t, map[string]bool{"delegated": true, "synced": true, "referenced": true}, names)
	require.NotNil(t, scoped.Counts)
	assert.Equal(t, 3, scoped.Counts.All, "the counts share the scope")
	assert.Equal(t, int64(3), scoped.Pagination.Total)

	// Without the explicit scope the selected node does not narrow anything:
	// the certificate picker of the site editor and every other caller keep
	// receiving the full list.
	full := serveCertList(t, node, "?with_counts=1")
	assert.Len(t, full.Data, len(records))
	require.NotNil(t, full.Counts)
	assert.Equal(t, len(records), full.Counts.All)
	assert.Equal(t, int64(len(records)), full.Pagination.Total)

	// The scope of another node sees only its own certificate.
	otherNode := &model.Node{Model: model.Model{ID: 99}, Name: "other"}
	other := serveCertList(t, otherNode, "?scope=node&with_counts=1")
	require.Len(t, other.Data, 1)
	assert.Equal(t, "unrelated", other.Data[0].Name)

	// A scope without a matching certificate answers an empty page, not an error.
	emptyNode := &model.Node{Model: model.Model{ID: 123}, Name: "empty"}
	empty := serveCertList(t, emptyNode, "?scope=node&with_counts=1")
	assert.Empty(t, empty.Data)
	require.NotNil(t, empty.Counts)
	assert.Zero(t, empty.Counts.All)
}

func TestCertGetIgnoresNodeScope(t *testing.T) {
	db := setupAgentCertAPI(t)

	node := &model.Node{Model: model.Model{ID: 7}, Name: "router"}
	record := &model.Cert{Name: "elsewhere", SyncNodeIds: []uint64{99}}
	require.NoError(t, db.Create(record).Error)

	router := gin.New()
	router.Use(withSelectedNode(node))
	router.GET("/certs/:id", GetCert)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/certs/"+strconv.FormatUint(record.ID, 10), nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var response map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.Equal(t, "elsewhere", response["name"])
}

// newDeletableAgentNode creates a node whose credential signs requests to an
// httptest server that answers them with the given handler.
func newDeletableAgentNode(t *testing.T, db *gorm.DB, answer func(http.ResponseWriter, *http.Request)) *model.Node {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(server.Close)

	originalSecret := settings.CryptoSettings.Secret
	originalInstance := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "certificate-agent-test-root"
	settings.NodeSettings.InstanceID = "55555555-5555-4555-8555-555555555555"
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalSecret
		settings.NodeSettings.InstanceID = originalInstance
	})

	const nodeID uint64 = 1
	encrypted, err := nodeauth.EncryptPrivateCredential(nodeauth.LegacyCredentialPurpose(nodeID), []byte("node-secret"))
	require.NoError(t, err)
	node := &model.Node{
		Model:                 model.Model{ID: nodeID},
		Name:                  "router",
		URL:                   server.URL,
		Enabled:               true,
		AuthMethod:            model.NodeAuthMethodLegacy,
		EncryptedLegacySecret: encrypted,
	}
	require.NoError(t, db.Create(node).Error)
	return node
}

func TestRemoveCertWithRemoveRemoteDeletesNodeFiles(t *testing.T) {
	t.Run("node refuses while the configuration still loads the files", func(t *testing.T) {
		db := setupAgentCertAPI(t)
		node := newDeletableAgentNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			// The handler runs on the server goroutine; assert is safe there.
			assert.Equal(t, http.MethodDelete, r.Method)
			assert.Equal(t, "/api/cert_sync", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"scope":"cert","code":50071,"message":"the Nginx configuration still loads the certificate"}`))
		})
		record := &model.Cert{Name: "kept", SyncNodeIds: []uint64{node.ID}}
		require.NoError(t, db.Create(record).Error)

		router := gin.New()
		router.Use(withSelectedNode(node))
		router.DELETE("/certs/:id", RemoveCert)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/certs/"+strconv.FormatUint(record.ID, 10)+"?remove_remote=true", nil))

		assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		var count int64
		require.NoError(t, db.Model(&model.Cert{}).Where("id = ?", record.ID).Count(&count).Error)
		assert.Equal(t, int64(1), count, "the record is kept when the node refuses")
	})

	t.Run("node accepts the removal", func(t *testing.T) {
		db := setupAgentCertAPI(t)
		node := newDeletableAgentNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodDelete, r.Method)
			assert.Equal(t, "/api/cert_sync", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":"ok"}`))
		})
		record := &model.Cert{Name: "removed", SyncNodeIds: []uint64{node.ID}}
		require.NoError(t, db.Create(record).Error)

		router := gin.New()
		router.Use(withSelectedNode(node))
		router.DELETE("/certs/:id", RemoveCert)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/certs/"+strconv.FormatUint(record.ID, 10)+"?remove_remote=true", nil))

		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var count int64
		require.NoError(t, db.Model(&model.Cert{}).Where("id = ?", record.ID).Count(&count).Error)
		assert.Zero(t, count, "the controller record is removed")
	})

	t.Run("the node files stay by default", func(t *testing.T) {
		db := setupAgentCertAPI(t)
		var calls int
		node := newDeletableAgentNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusOK)
		})
		record := &model.Cert{Name: "local", SyncNodeIds: []uint64{node.ID}}
		require.NoError(t, db.Create(record).Error)

		router := gin.New()
		router.Use(withSelectedNode(node))
		router.DELETE("/certs/:id", RemoveCert)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/certs/"+strconv.FormatUint(record.ID, 10), nil))

		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Zero(t, calls, "without remove_remote the controller never talks to the node")
	})
}
