package agentnode

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// writeTestNginxZip writes a small nginx archive and returns its bytes, so a
// test can compare the restore body against the exact archive on disk.
func writeTestNginxZip(t *testing.T) (string, []byte) {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.Create("nginx.conf")
	require.NoError(t, err)
	_, err = entry.Write([]byte("events {}\nhttp {}\n"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	path := filepath.Join(t.TempDir(), "nginx.zip")
	require.NoError(t, os.WriteFile(path, buffer.Bytes(), 0o600))
	return path, buffer.Bytes()
}

// newTestPairedAgentNode stores a paired node so the test exercises the real
// request signing of a user-initiated node request.
func newTestPairedAgentNode(t *testing.T, database *gorm.DB, name, targetURL string) *model.Node {
	t.Helper()
	require.NoError(t, database.AutoMigrate(&model.NodeCredential{}))

	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	node := &model.Node{
		Name:             name,
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodPaired,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)

	credentialID := fmt.Sprintf("test-credential-%d", node.ID)
	encrypted, err := nodeauth.EncryptPrivateCredential(nodeauth.SigningCredentialPurpose(credentialID), privateKey)
	require.NoError(t, err)
	require.NoError(t, database.Create(&model.NodeCredential{
		NodeID:              node.ID,
		CredentialID:        credentialID,
		TargetInstanceID:    settings.NodeSettings.InstanceID,
		PublicKey:           publicKey,
		EncryptedPrivateKey: encrypted,
		Status:              model.NodeCredentialStatusActive,
	}).Error)
	return node
}

func TestClientRestoreNginxStreamsASignedBody(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	zipPath, zipBytes := writeTestNginxZip(t)

	var (
		request struct {
			NginxZip string   `json:"nginx_zip"`
			Apply    string   `json:"apply"`
			Exclude  []string `json:"exclude"`
		}
		contentLength int64
		contentDigest string
		signature     string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != restorePath || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		contentLength = r.ContentLength
		contentDigest = r.Header.Get("Content-Digest")
		signature = r.Header.Get("Signature")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"restored": true,
			"conf_dir": "/etc/nginx",
			"excluded": ["conf.d/nginx-ui.conf"],
			"test": {"message": "test is successful", "level": 1},
			"reload": {"message": "reloaded", "level": 1}
		}`))
	}))
	t.Cleanup(server.Close)
	node := newTestPairedAgentNode(t, database, "agent", server.URL)

	result, err := ClientFor(node).RestoreNginx(context.Background(), zipPath, []string{"conf.d/nginx-ui.conf"})
	require.NoError(t, err)

	assert.True(t, result.Restored)
	assert.Equal(t, "/etc/nginx", result.ConfDir)
	assert.Equal(t, []string{"conf.d/nginx-ui.conf"}, result.Excluded)
	require.NotNil(t, result.Test)
	assert.Equal(t, 1, result.Test.Level)
	require.NotNil(t, result.Reload)
	assert.Equal(t, "reloaded", result.Reload.Message)

	assert.Equal(t, "reload", request.Apply)
	assert.Equal(t, []string{"conf.d/nginx-ui.conf"}, request.Exclude)
	decoded, err := base64.StdEncoding.DecodeString(request.NginxZip)
	require.NoError(t, err)
	assert.Equal(t, zipBytes, decoded)

	// The body is streamed from a temporary file, but signing still covers it
	// and the announced length matches the base64-inflated payload.
	assert.Greater(t, contentLength, int64(len(zipBytes)))
	assert.NotEmpty(t, contentDigest)
	assert.True(t, strings.HasPrefix(signature, "nginxui=:"), "signature = %q", signature)
}

func TestClientRestoreNginxMapsAgentErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    int
		message string
	}{
		{
			name:    "nginx test failure",
			status:  http.StatusUnprocessableEntity,
			body:    `{"scope":"nginx","code":50000,"message":"nginx error: {0}","params":["unexpected end of file"]}`,
			want:    http.StatusUnprocessableEntity,
			message: "nginx error: unexpected end of file",
		},
		{
			name:    "busy",
			status:  http.StatusServiceUnavailable,
			body:    `{"scope":"files","code":50300,"message":"another apply is running"}`,
			want:    http.StatusServiceUnavailable,
			message: "another apply is running",
		},
		{
			name:    "internal failure",
			status:  http.StatusInternalServerError,
			body:    `{"message":"write failed"}`,
			want:    http.StatusInternalServerError,
			message: "write failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withTestSettings(t)
			database := newTestDB(t)
			zipPath, _ := writeTestNginxZip(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)
			node := newTestAgentNode(t, database, "agent", server.URL)

			_, err := ClientFor(node).RestoreNginx(context.Background(), zipPath, []string{"conf.d/nginx-ui.conf"})
			requireAgentError(t, err, tt.want, tt.message)
		})
	}
}

func TestClientRestoreNginxTimeoutIsUnknownOutcome(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	zipPath, _ := writeTestNginxZip(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	originalTimeout := clientRestoreTimeout
	clientRestoreTimeout = 20 * time.Millisecond
	t.Cleanup(func() { clientRestoreTimeout = originalTimeout })

	_, err := ClientFor(node).RestoreNginx(context.Background(), zipPath, []string{"conf.d/nginx-ui.conf"})
	requireAgentError(t, err, http.StatusGatewayTimeout, "outcome is unknown")
}

// restoreTestZipEntry is one entry of a test nginx archive.
type restoreTestZipEntry struct {
	Name     string
	Content  string
	Mode     os.FileMode
	Modified time.Time
}

// writeRestoreTestZip writes a test nginx archive and returns its path and
// exact bytes.
func writeRestoreTestZip(t *testing.T, entries []restoreTestZipEntry) (string, []byte) {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &zip.FileHeader{
			Name:   entry.Name,
			Method: zip.Deflate,
		}
		header.SetMode(entry.Mode)
		header.Modified = entry.Modified
		part, err := writer.CreateHeader(header)
		require.NoError(t, err)
		_, err = part.Write([]byte(entry.Content))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	path := filepath.Join(t.TempDir(), "nginx.zip")
	require.NoError(t, os.WriteFile(path, buffer.Bytes(), 0o600))
	return path, buffer.Bytes()
}

// restoreTestZipFile is one decoded entry of a restored nginx archive.
type restoreTestZipFile struct {
	Content  string
	Mode     os.FileMode
	Modified time.Time
}

// readRestoreTestZip decodes every entry of an archive.
func readRestoreTestZip(t *testing.T, data []byte) map[string]restoreTestZipFile {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	files := make(map[string]restoreTestZipFile, len(reader.File))
	for _, file := range reader.File {
		opened, err := file.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(opened)
		require.NoError(t, err)
		require.NoError(t, opened.Close())
		files[file.Name] = restoreTestZipFile{
			Content:  string(content),
			Mode:     file.Mode(),
			Modified: file.Modified,
		}
	}
	return files
}

// restoreEnabledLinkTestEntries builds an archive with enabled links in both
// the extensionless and the .conf forms, including a collision between them.
func restoreEnabledLinkTestEntries(timestamp time.Time) []restoreTestZipEntry {
	const (
		fileMode = os.FileMode(0o644)
		linkMode = os.ModeSymlink | 0o777
		dirMode  = os.ModeDir | 0o755
	)
	return []restoreTestZipEntry{
		{Name: "nginx.conf", Content: "events {}\nhttp {}\n", Mode: fileMode, Modified: timestamp},
		{Name: "sites-available/app", Content: "server {\n    listen 80;\n}\n", Mode: fileMode, Modified: timestamp},
		{Name: "sites-enabled/", Mode: dirMode, Modified: timestamp},
		{Name: "sites-enabled/app", Content: "../sites-available/app", Mode: linkMode, Modified: timestamp},
		{Name: "sites-enabled/old_nginx_ui_maintenance", Content: "../sites-available/old", Mode: linkMode, Modified: timestamp},
		{Name: "sites-enabled/both", Content: "../sites-available/both-legacy", Mode: linkMode, Modified: timestamp},
		{Name: "sites-enabled/both.conf", Content: "../sites-available/both", Mode: linkMode, Modified: timestamp},
		{Name: "sites-enabled/keep.conf", Content: "../sites-available/keep", Mode: linkMode, Modified: timestamp},
		{Name: "streams-enabled/tcp", Content: "../streams-available/tcp", Mode: linkMode, Modified: timestamp},
		{Name: "sites-enabled/nested/keep", Content: "server {}\n", Mode: fileMode, Modified: timestamp},
		{Name: "conf.d/extra", Content: "# extra\n", Mode: fileMode, Modified: timestamp},
	}
}

// restoreTestAgentRequest is the captured body of one restore request.
type restoreTestAgentRequest struct {
	NginxZip string   `json:"nginx_zip"`
	Apply    string   `json:"apply"`
	Exclude  []string `json:"exclude"`
}

// restoreTestAgent is a fake agent that answers GET /api/node and
// POST /api/agent/restore.
type restoreTestAgent struct {
	mu              sync.Mutex
	server          *httptest.Server
	nodeOS          string
	nodeFactsStatus int
	nodeFactsCalls  int
	request         *restoreTestAgentRequest
}

func newRestoreTestAgent(t *testing.T, goos string) *restoreTestAgent {
	t.Helper()
	agent := &restoreTestAgent{nodeOS: goos}
	agent.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/node" && r.Method == http.MethodGet:
			agent.mu.Lock()
			agent.nodeFactsCalls++
			status := agent.nodeFactsStatus
			reportedOS := agent.nodeOS
			agent.mu.Unlock()
			if status != 0 {
				writeSiteTestJSON(w, status, map[string]any{"message": "node facts unavailable"})
				return
			}
			writeSiteTestJSON(w, http.StatusOK, map[string]any{
				"node_runtime_info": map[string]any{"os": reportedOS},
				"agent_mode":        true,
				"agent_protocol":    2,
			})
		case r.URL.Path == restorePath && r.Method == http.MethodPost:
			var request restoreTestAgentRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				writeSiteTestJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid body"})
				return
			}
			agent.mu.Lock()
			agent.request = &request
			agent.mu.Unlock()
			writeSiteTestJSON(w, http.StatusOK, map[string]any{
				"restored": true,
				"conf_dir": "/etc/nginx",
				"excluded": []string{},
			})
		default:
			writeSiteTestJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
		}
	}))
	t.Cleanup(agent.server.Close)
	return agent
}

func (a *restoreTestAgent) setNodeOS(goos string) {
	a.mu.Lock()
	a.nodeOS = goos
	a.mu.Unlock()
}

func (a *restoreTestAgent) setNodeFactsStatus(status int) {
	a.mu.Lock()
	a.nodeFactsStatus = status
	a.mu.Unlock()
}

func (a *restoreTestAgent) lastRequest(t *testing.T) restoreTestAgentRequest {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NotNil(t, a.request)
	return *a.request
}

func (a *restoreTestAgent) nodeFactsRequestCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.nodeFactsCalls
}

func TestClientRestoreNginxRewritesArchiveForWindows(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	timestamp := time.Date(2026, time.January, 2, 3, 4, 6, 0, time.UTC)
	input := restoreEnabledLinkTestEntries(timestamp)
	zipPath, originalBytes := writeRestoreTestZip(t, input)
	agent := newRestoreTestAgent(t, "windows")
	node := newTestPairedAgentNode(t, database, "windows-agent", agent.server.URL)

	_, err := ClientFor(node).RestoreNginx(context.Background(), zipPath, []string{"conf.d/nginx-ui.conf"})
	require.NoError(t, err)
	request := agent.lastRequest(t)
	assert.Equal(t, "reload", request.Apply)
	assert.Equal(t, []string{"conf.d/nginx-ui.conf"}, request.Exclude)
	assert.Equal(t, 1, agent.nodeFactsRequestCount())

	decoded, err := base64.StdEncoding.DecodeString(request.NginxZip)
	require.NoError(t, err)
	assert.NotEqual(t, originalBytes, decoded)
	entries := readRestoreTestZip(t, decoded)
	require.Len(t, entries, len(input)-1, "the extensionless collision entry must be dropped")

	for _, dropped := range []string{"sites-enabled/app", "sites-enabled/old_nginx_ui_maintenance", "sites-enabled/both", "streams-enabled/tcp"} {
		_, ok := entries[dropped]
		assert.False(t, ok, "%s must not remain in the Windows archive", dropped)
	}

	expectedLinks := map[string]string{
		"sites-enabled/app.conf":                      "../sites-available/app",
		"sites-enabled/old_nginx_ui_maintenance.conf": "../sites-available/old",
		"sites-enabled/both.conf":                     "../sites-available/both",
		"sites-enabled/keep.conf":                     "../sites-available/keep",
		"streams-enabled/tcp.conf":                    "../streams-available/tcp",
	}
	for name, target := range expectedLinks {
		entry, ok := entries[name]
		require.True(t, ok, "missing %s", name)
		assert.Equal(t, target, entry.Content, "the symlink target of %s must stay intact", name)
		assert.Equal(t, os.ModeSymlink|0o777, entry.Mode, "the mode of %s must be kept", name)
		assert.True(t, entry.Modified.Equal(timestamp), "the timestamp of %s must be kept: %v", name, entry.Modified)
	}

	inputByName := make(map[string]restoreTestZipEntry, len(input))
	for _, entry := range input {
		inputByName[entry.Name] = entry
	}
	for _, name := range []string{"nginx.conf", "sites-available/app", "sites-enabled/", "sites-enabled/nested/keep", "conf.d/extra"} {
		got, ok := entries[name]
		require.True(t, ok, "missing unchanged entry %s", name)
		want := inputByName[name]
		assert.Equal(t, want.Content, got.Content, "content of %s", name)
		assert.Equal(t, want.Mode, got.Mode, "mode of %s", name)
		assert.True(t, got.Modified.Equal(want.Modified), "timestamp of %s: %v", name, got.Modified)
	}
}

func TestClientRestoreNginxKeepsArchiveWithoutWindowsOS(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*restoreTestAgent)
	}{
		{
			name:      "linux node",
			configure: func(agent *restoreTestAgent) { agent.setNodeOS("linux") },
		},
		{
			name:      "missing OS field",
			configure: func(agent *restoreTestAgent) { agent.setNodeOS("") },
		},
		{
			name:      "node facts unavailable",
			configure: func(agent *restoreTestAgent) { agent.setNodeFactsStatus(http.StatusNotFound) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withTestSettings(t)
			database := newTestDB(t)
			timestamp := time.Date(2026, time.January, 2, 3, 4, 6, 0, time.UTC)
			zipPath, zipBytes := writeRestoreTestZip(t, restoreEnabledLinkTestEntries(timestamp))
			agent := newRestoreTestAgent(t, "")
			tt.configure(agent)
			node := newTestPairedAgentNode(t, database, "agent", agent.server.URL)

			_, err := ClientFor(node).RestoreNginx(context.Background(), zipPath, []string{"conf.d/nginx-ui.conf"})
			require.NoError(t, err)
			request := agent.lastRequest(t)
			decoded, err := base64.StdEncoding.DecodeString(request.NginxZip)
			require.NoError(t, err)
			assert.Equal(t, zipBytes, decoded, "the archive must be sent byte-for-byte")
			assert.Equal(t, 1, agent.nodeFactsRequestCount())
		})
	}
}
