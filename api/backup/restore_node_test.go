package backup

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	internalbackup "github.com/0xJacky/Nginx-UI/internal/backup"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cosysettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// setupRestoreNode reuses the restore auth fixture (login, secure session and
// demo gates) and adds the node tables the restore-to-node endpoint needs.
func setupRestoreNode(t *testing.T) restoreAuthFixture {
	t.Helper()
	fixture := setupRestoreAuth(t)
	require.NoError(t, fixture.database.AutoMigrate(&model.Node{}))
	agentnode.ResetInfoCache()
	t.Cleanup(agentnode.ResetInfoCache)
	return fixture
}

// restoreNodeDatabaseArchive builds a backup whose nginx-ui directory carries a
// database with one source account, so an import has something to copy.
func restoreNodeDatabaseArchive(t *testing.T) internalbackup.Result {
	t.Helper()
	databasePath := filepath.Join(filepath.Dir(cosysettings.ConfPath), settings.DatabaseSettings.GetName()+".db")
	database, err := gorm.Open(sqlite.Open(databasePath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Exec(`CREATE TABLE users (
		id INTEGER PRIMARY KEY,
		name TEXT,
		password TEXT,
		status INTEGER,
		created_at DATETIME,
		updated_at DATETIME
	)`).Error)
	require.NoError(t, database.Exec(`INSERT INTO users
		(id, name, password, status, created_at, updated_at)
		VALUES (1, 'migrated-admin', 'source-password-hash', 1, '2026-01-01 00:00:00', '2026-01-01 00:00:00')`).Error)
	connection, err := database.DB()
	require.NoError(t, err)
	require.NoError(t, connection.Close())

	archive, err := internalbackup.Backup()
	require.NoError(t, err)
	return archive
}

// restoreNodeRequest builds the multipart upload of the endpoint. The caller
// sets the form fields the test cares about.
func restoreNodeRequest(t *testing.T, token string, archive internalbackup.Result, fields map[string]string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	upload, err := writer.CreateFormFile("backup_file", "backup.zip")
	require.NoError(t, err)
	_, err = upload.Write(archive.BackupContent)
	require.NoError(t, err)
	require.NoError(t, writer.WriteField("security_token", archive.AESKey+":"+archive.AESIv))
	for key, value := range fields {
		require.NoError(t, writer.WriteField(key, value))
	}
	require.NoError(t, writer.Close())

	request := httptest.NewRequest(http.MethodPost, "/api/backup/restore_node", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+token)
	return request
}

func serveRestoreNode(fixture restoreAuthFixture, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	fixture.router.ServeHTTP(recorder, request)
	return recorder
}

// restoreNodeAgent is a fake standalone agent that answers the classification
// request and records every restore request it receives.
type restoreNodeAgent struct {
	server *httptest.Server
	info   agentnode.Info
	status int
	body   string

	mu       sync.Mutex
	restores []restoreNodeAgentRequest
}

type restoreNodeAgentRequest struct {
	NginxZip string   `json:"nginx_zip"`
	Apply    string   `json:"apply"`
	Exclude  []string `json:"exclude"`
}

func newRestoreNodeAgent(t *testing.T, info agentnode.Info, status int, body string) *restoreNodeAgent {
	t.Helper()
	agent := &restoreNodeAgent{info: info, status: status, body: body}
	agent.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(agent.info)
		case "/api/agent/restore":
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			var request restoreNodeAgentRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			agent.mu.Lock()
			agent.restores = append(agent.restores, request)
			agent.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(agent.status)
			_, _ = w.Write([]byte(agent.body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(agent.server.Close)
	return agent
}

func (agent *restoreNodeAgent) restoreRequests() []restoreNodeAgentRequest {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	return append([]restoreNodeAgentRequest(nil), agent.restores...)
}

// newRestoreNodeRecord stores an enabled legacy-authenticated node pointing at
// the fake agent.
func newRestoreNodeRecord(t *testing.T, database *gorm.DB, name, targetURL string) *model.Node {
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
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("restore-node-test-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

// plainNginxZip opens the fixture backup the same way the endpoint does and
// returns the decrypted nginx.zip bytes every node must receive.
func plainNginxZip(t *testing.T, archive internalbackup.Result) []byte {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "backup.zip")
	require.NoError(t, os.WriteFile(archivePath, archive.BackupContent, 0o600))
	key, err := base64.StdEncoding.DecodeString(archive.AESKey)
	require.NoError(t, err)
	iv, err := base64.StdEncoding.DecodeString(archive.AESIv)
	require.NoError(t, err)
	opened, err := internalbackup.OpenBackup(archivePath, key, iv, filepath.Join(t.TempDir(), "open"))
	require.NoError(t, err)
	t.Cleanup(opened.Cleanup)
	content, err := os.ReadFile(opened.NginxZip)
	require.NoError(t, err)
	return content
}

func TestRestoreNodeRouteKeepsRestoreGates(t *testing.T) {
	fixture := setupRestoreNode(t)

	t.Run("no authentication", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/api/backup/restore_node", nil)
		recorder := serveRestoreNode(fixture, request)
		require.Equal(t, http.StatusForbidden, recorder.Code)
	})

	t.Run("service token", func(t *testing.T) {
		_, token, err := internalmcp.CreateServiceToken(
			"restore-node-writer", []string{model.APITokenScopeWrite}, nil, fixture.admin.ID)
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodPost, "/api/backup/restore_node", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := serveRestoreNode(fixture, request)
		require.Equal(t, http.StatusForbidden, recorder.Code)
	})

	t.Run("demo mode", func(t *testing.T) {
		settings.NodeSettings.Demo = true
		defer func() { settings.NodeSettings.Demo = false }()
		request := restoreNodeRequest(t, fixture.token, fixture.backup, map[string]string{
			"restore_nginx":   "false",
			"import_nginx_ui": "true",
		})
		recorder := serveRestoreNode(fixture, request)
		require.NotEqual(t, http.StatusOK, recorder.Code)
		require.Contains(t, recorder.Body.String(), "40300")
		require.Contains(t, recorder.Body.String(), "disabled in demo mode")
	})
}

func TestRestoreNodeValidatesSwitchesAndNodeIDs(t *testing.T) {
	fixture := setupRestoreNode(t)

	t.Run("both switches off", func(t *testing.T) {
		request := restoreNodeRequest(t, fixture.token, fixture.backup, map[string]string{
			"restore_nginx":   "false",
			"import_nginx_ui": "false",
		})
		recorder := serveRestoreNode(fixture, request)
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	malformed := []struct {
		name    string
		nodeIDs string
	}{
		{name: "empty", nodeIDs: ""},
		{name: "empty list", nodeIDs: "[]"},
		{name: "not json", nodeIDs: "not-json"},
		{name: "object", nodeIDs: `{"id":1}`},
		{name: "strings", nodeIDs: `["one"]`},
	}
	for _, tt := range malformed {
		t.Run("restore_nginx with "+tt.name+" node_ids", func(t *testing.T) {
			request := restoreNodeRequest(t, fixture.token, fixture.backup, map[string]string{
				"restore_nginx":   "true",
				"import_nginx_ui": "false",
				"node_ids":        tt.nodeIDs,
			})
			recorder := serveRestoreNode(fixture, request)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		})
	}

	t.Run("restore_nginx off ignores node_ids", func(t *testing.T) {
		archive := restoreNodeDatabaseArchive(t)
		request := restoreNodeRequest(t, fixture.token, archive, map[string]string{
			"restore_nginx":   "false",
			"import_nginx_ui": "true",
			"node_ids":        "not-json",
		})
		recorder := serveRestoreNode(fixture, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	})
}

func TestRestoreNodeImportFailureTouchesNoNode(t *testing.T) {
	fixture := setupRestoreNode(t)
	good := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapFiles, agentproto.CapRestore},
	}, http.StatusOK, `{"restored":true,"conf_dir":"/etc/nginx","excluded":[]}`)
	node := newRestoreNodeRecord(t, fixture.database, "edge-1", good.server.URL)

	// The fixture backup was produced from an instance without a database
	// file, so opening it succeeds but the import cannot read the source.
	request := restoreNodeRequest(t, fixture.token, fixture.backup, map[string]string{
		"restore_nginx":   "true",
		"import_nginx_ui": "true",
		"node_ids":        fmt.Sprintf("[%d]", node.ID),
	})
	recorder := serveRestoreNode(fixture, request)

	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "4952")
	require.Empty(t, good.restoreRequests(), "no node may be touched when the import fails")
}

func TestRestoreNodePushesGoodNodeAndRejectsUnsupportedNodes(t *testing.T) {
	fixture := setupRestoreNode(t)

	goodAgent := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapFiles, agentproto.CapRestore},
	}, http.StatusOK, `{
		"restored": true,
		"conf_dir": "/etc/nginx",
		"excluded": ["conf.d/nginx-ui.conf"],
		"test": {"message": "test is successful", "level": 1},
		"reload": {"message": "reloaded", "level": 1}
	}`)
	fullInstance := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     false,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapRestore},
	}, http.StatusOK, `{}`)
	withoutRestore := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapFiles},
	}, http.StatusOK, `{}`)

	good := newRestoreNodeRecord(t, fixture.database, "edge-good", goodAgent.server.URL)
	full := newRestoreNodeRecord(t, fixture.database, "edge-full", fullInstance.server.URL)
	without := newRestoreNodeRecord(t, fixture.database, "edge-no-restore", withoutRestore.server.URL)

	request := restoreNodeRequest(t, fixture.token, fixture.backup, map[string]string{
		"restore_nginx":   "true",
		"import_nginx_ui": "false",
		"node_ids":        fmt.Sprintf(`[%d,%d,%d,999,%d]`, good.ID, full.ID, without.ID, good.ID),
	})
	recorder := serveRestoreNode(fixture, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response RestoreNodeResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Nil(t, response.Import)
	require.Len(t, response.Nodes, 4)

	assertRestoreNodeSuccess(t, response.Nodes[0], good, []string{"conf.d/nginx-ui.conf"})
	require.Equal(t, "not a standalone agent", response.Nodes[1].Error)
	require.False(t, response.Nodes[1].Success)
	require.Equal(t, "agent does not support restore", response.Nodes[2].Error)
	require.False(t, response.Nodes[2].Success)
	require.Equal(t, uint64(999), response.Nodes[3].NodeID)
	require.False(t, response.Nodes[3].Success)
	require.Contains(t, response.Nodes[3].Error, "was not found")

	require.Len(t, goodAgent.restoreRequests(), 1)
	require.Empty(t, fullInstance.restoreRequests())
	require.Empty(t, withoutRestore.restoreRequests())

	pushed := goodAgent.restoreRequests()[0]
	require.Equal(t, "reload", pushed.Apply)
	require.Equal(t, []string{"conf.d/nginx-ui.conf"}, pushed.Exclude)
	decoded, err := base64.StdEncoding.DecodeString(pushed.NginxZip)
	require.NoError(t, err)
	require.Equal(t, plainNginxZip(t, fixture.backup), decoded)
	archive, err := zip.NewReader(bytes.NewReader(decoded), int64(len(decoded)))
	require.NoError(t, err)
	require.NotEmpty(t, archive.File)

	// The frontend types declare excluded as an array; it must never be null.
	var payload map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Nil(t, payload["import"])
	nodes, ok := payload["nodes"].([]any)
	require.True(t, ok)
	for _, entry := range nodes {
		node, ok := entry.(map[string]any)
		require.True(t, ok)
		require.IsType(t, []any{}, node["excluded"])
	}
}

func assertRestoreNodeSuccess(t *testing.T, result RestoreNodeResult, node *model.Node, excluded []string) {
	t.Helper()
	require.True(t, result.Success)
	require.Equal(t, node.ID, result.NodeID)
	require.Equal(t, node.Name, result.Name)
	require.Equal(t, "/etc/nginx", result.ConfDir)
	require.Equal(t, excluded, result.Excluded)
	require.NotNil(t, result.Test)
	require.Equal(t, 1, result.Test.Level)
	require.NotNil(t, result.Reload)
	require.Equal(t, "reloaded", result.Reload.Message)
	require.Empty(t, result.Error)
}

func TestRestoreNodeReportsNodeFailuresPerNode(t *testing.T) {
	fixture := setupRestoreNode(t)

	nginxFailure := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapRestore},
	}, http.StatusUnprocessableEntity,
		`{"scope":"nginx","code":50000,"message":"nginx error: {0}","params":["conflicting server name"]}`)
	internalFailure := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapRestore},
	}, http.StatusInternalServerError, `{"message":"replace failed"}`)
	busy := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapRestore},
	}, http.StatusServiceUnavailable, `{"message":"another apply is running"}`)
	goodAgent := newRestoreNodeAgent(t, agentnode.Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapRestore},
	}, http.StatusOK, `{
		"restored": true,
		"conf_dir": "/etc/nginx",
		"excluded": [],
		"test": {"message": "test is successful", "level": 1},
		"reload": {"message": "reloaded", "level": 1}
	}`)

	deadServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := deadServer.URL
	deadServer.Close()

	nginxNode := newRestoreNodeRecord(t, fixture.database, "edge-422", nginxFailure.server.URL)
	internalNode := newRestoreNodeRecord(t, fixture.database, "edge-500", internalFailure.server.URL)
	busyNode := newRestoreNodeRecord(t, fixture.database, "edge-503", busy.server.URL)
	deadNode := newRestoreNodeRecord(t, fixture.database, "edge-dead", deadURL)
	goodNode := newRestoreNodeRecord(t, fixture.database, "edge-ok", goodAgent.server.URL)

	request := restoreNodeRequest(t, fixture.token, fixture.backup, map[string]string{
		"restore_nginx":   "true",
		"import_nginx_ui": "false",
		"node_ids": fmt.Sprintf(`[%d,%d,%d,%d,%d]`,
			nginxNode.ID, internalNode.ID, busyNode.ID, deadNode.ID, goodNode.ID),
	})
	recorder := serveRestoreNode(fixture, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response RestoreNodeResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Nodes, 5)

	// A 422 carries the nginx test output the agent reported.
	require.False(t, response.Nodes[0].Success)
	require.Contains(t, response.Nodes[0].Error, "nginx error: conflicting server name")

	require.False(t, response.Nodes[1].Success)
	require.Equal(t, "replace failed", response.Nodes[1].Error)

	require.False(t, response.Nodes[2].Success)
	require.Equal(t, "node is busy", response.Nodes[2].Error)

	require.False(t, response.Nodes[3].Success)
	require.NotEmpty(t, response.Nodes[3].Error)

	assertRestoreNodeSuccess(t, response.Nodes[4], goodNode, []string{})

	require.Len(t, nginxFailure.restoreRequests(), 1)
	require.Len(t, internalFailure.restoreRequests(), 1)
	require.Len(t, busy.restoreRequests(), 1)
	require.Len(t, goodAgent.restoreRequests(), 1)
}

func TestRestoreNodeImportReturnsFrontendShapedArrays(t *testing.T) {
	fixture := setupRestoreNode(t)
	archive := restoreNodeDatabaseArchive(t)

	request := restoreNodeRequest(t, fixture.token, archive, map[string]string{
		"restore_nginx":   "false",
		"import_nginx_ui": "true",
	})
	recorder := serveRestoreNode(fixture, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var payload map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.NotEmpty(t, payload["trust_level"])
	require.IsType(t, []any{}, payload["nodes"])
	require.Empty(t, payload["nodes"])
	require.NotContains(t, recorder.Body.String(), "null")

	importResult, ok := payload["import"].(map[string]any)
	require.True(t, ok)
	require.IsType(t, []any{}, importResult["tables"])
	require.IsType(t, []any{}, importResult["cleared_columns"])

	certFiles, ok := importResult["cert_files"].(map[string]any)
	require.True(t, ok)
	for _, key := range []string{"copied", "skipped", "failed"} {
		require.IsType(t, []any{}, certFiles[key], "cert_files.%s", key)
	}

	tables := importResult["tables"].([]any)
	usersImported := false
	for _, entry := range tables {
		table, ok := entry.(map[string]any)
		require.True(t, ok)
		require.IsType(t, []any{}, table["notes"])
		if table["table"] == "users" {
			usersImported = true
			require.GreaterOrEqual(t, table["inserted"].(float64), float64(1))
		}
	}
	require.True(t, usersImported, "the users table must be part of the import result")

	var migrated model.User
	require.NoError(t, fixture.database.
		Where("name = ?", "migrated-admin").
		First(&migrated).Error)
}

// TestRestoreNodeFixtureDatabaseProvesImportIsAdditive keeps the database
// fixture honest: the controller keeps its own account while the imported one
// is added with a new id.
func TestRestoreNodeFixtureDatabaseProvesImportIsAdditive(t *testing.T) {
	fixture := setupRestoreNode(t)
	archive := restoreNodeDatabaseArchive(t)

	request := restoreNodeRequest(t, fixture.token, archive, map[string]string{
		"restore_nginx":   "false",
		"import_nginx_ui": "true",
	})
	recorder := serveRestoreNode(fixture, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var existing model.User
	require.NoError(t, fixture.database.Where("name = ?", "restore-admin").First(&existing).Error)
	require.Equal(t, fixture.admin.Password, existing.Password)

	var imported model.User
	require.NoError(t, fixture.database.Where("name = ?", "migrated-admin").First(&imported).Error)
	require.NotEqual(t, fixture.admin.ID, imported.ID)
}
