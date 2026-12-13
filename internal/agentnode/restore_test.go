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
