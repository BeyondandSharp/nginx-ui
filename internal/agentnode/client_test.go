package agentnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requireAgentError(t *testing.T, err error, status int, message string) {
	t.Helper()
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, status, agentErr.Status)
	if message != "" {
		assert.Contains(t, agentErr.Message, message)
	}
	assert.NotContains(t, agentErr.Message, "agent-test-node-secret")
}

func TestClientSites(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/sites" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("with_content") != "1" || r.URL.Query().Get("name") != "luci" {
			http.Error(w, "unexpected query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"conf_dir":"/srv/nginx","data":[{
			"name":"luci",
			"available_path":"/srv/nginx/sites-available/luci",
			"modified_at":"2026-12-05T10:00:00+08:00",
			"size":2048,
			"status":"enabled",
			"enabled_kind":"symlink",
			"enabled_target":"../sites-available/luci",
			"content_sha256":"abc",
			"content":"server {}",
			"content_omitted":false,
			"error":""
		}]}`))
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	response, err := ClientFor(node).Sites(context.Background(), "luci", true)
	require.NoError(t, err)
	require.Len(t, response.Data, 1)
	assert.Equal(t, "/srv/nginx", response.ConfDir)
	entry := response.Data[0]
	assert.Equal(t, "luci", entry.Name)
	assert.Equal(t, "/srv/nginx/sites-available/luci", entry.AvailablePath)
	assert.Equal(t, "enabled", entry.Status)
	assert.Equal(t, "symlink", entry.EnabledKind)
	assert.Equal(t, "../sites-available/luci", entry.EnabledTarget)
	assert.Equal(t, "abc", entry.ContentSHA256)
	assert.Equal(t, "server {}", entry.Content)
	assert.Equal(t, int64(2048), entry.Size)
	assert.Equal(t, 2026, entry.ModifiedAt.Year())
	assert.Equal(t, time.December, entry.ModifiedAt.Month())
}

func TestClientApplyFilesSuccess(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	mode := 420
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/files/apply" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var request ApplyRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(request.Ops) != 2 || request.Ops[0].Op != "write" || request.Ops[1].Op != "symlink" {
			http.Error(w, "unexpected ops", http.StatusBadRequest)
			return
		}
		if request.Ops[0].Mode == nil || *request.Ops[0].Mode != mode {
			http.Error(w, "mode was not sent", http.StatusBadRequest)
			return
		}
		if request.Ops[0].IfMatch != "absent" || request.Apply != "reload" {
			http.Error(w, "if_match/apply were not sent", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"changed": true,
			"ops": [
				{"op":"write","path":"sites-available/app","result":"applied"},
				{"op":"symlink","path":"sites-enabled/app","result":"applied"}
			],
			"test": {"message":"test is successful","level":1},
			"reload": {"message":"reloaded","level":1}
		}`))
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	request := ApplyRequest{
		Ops: []FileOp{
			{Op: "write", Path: "sites-available/app", Content: "server {}", Mode: &mode, IfMatch: "absent"},
			{Op: "symlink", Path: "sites-enabled/app", Target: "../sites-available/app"},
		},
		Apply: "reload",
	}
	result, err := ClientFor(node).ApplyFiles(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.Changed)
	require.Len(t, result.Ops, 2)
	assert.Equal(t, "applied", result.Ops[0].Result)
	require.NotNil(t, result.Test)
	assert.Equal(t, 1, result.Test.Level)
	require.NotNil(t, result.Reload)
	assert.Equal(t, "reloaded", result.Reload.Message)
}

func TestClientApplyFilesMapsAgentStatuses(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    int
		message string
	}{
		{
			name:    "conflict",
			status:  http.StatusConflict,
			body:    `{"scope":"site","code":40900,"message":"the file was modified concurrently"}`,
			want:    http.StatusConflict,
			message: "the file was modified concurrently",
		},
		{
			name:    "nginx test failure",
			status:  http.StatusUnprocessableEntity,
			body:    `{"scope":"nginx","code":50000,"message":"nginx error: unexpected end of file"}`,
			want:    http.StatusUnprocessableEntity,
			message: "nginx error: unexpected end of file",
		},
		{
			name:    "busy",
			status:  http.StatusServiceUnavailable,
			body:    `{"message":"another apply is running"}`,
			want:    http.StatusServiceUnavailable,
			message: "another apply is running",
		},
		{
			name:    "io failure",
			status:  http.StatusInternalServerError,
			body:    `{"message":"write failed"}`,
			want:    http.StatusInternalServerError,
			message: "write failed",
		},
		{
			name:   "status text fallback",
			status: http.StatusTeapot,
			body:   ``,
			want:   http.StatusTeapot,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withTestSettings(t)
			database := newTestDB(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)
			node := newTestAgentNode(t, database, "agent", server.URL)

			_, err := ClientFor(node).ApplyFiles(context.Background(), ApplyRequest{
				Ops: []FileOp{{Op: "remove", Path: "sites-available/app"}},
			})
			requireAgentError(t, err, tt.want, tt.message)
		})
	}
}

func TestClientMapsNodeCredentialRejection(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, err := ClientFor(node).Sites(context.Background(), "", false)
	requireAgentError(t, err, http.StatusBadGateway, "rejected the controller credential")
}

func TestClientUnreachableNode(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, err := ClientFor(node).Sites(context.Background(), "", false)
	requireAgentError(t, err, http.StatusBadGateway, "is unreachable")

	_, err = ClientFor(node).ApplyFiles(context.Background(), ApplyRequest{
		Ops: []FileOp{{Op: "remove", Path: "sites-available/app"}},
	})
	requireAgentError(t, err, http.StatusGatewayTimeout, "outcome is unknown")
}

func TestClientWriteTimeoutIsUnknownOutcome(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	originalTimeout := clientWriteTimeout
	clientWriteTimeout = 20 * time.Millisecond
	t.Cleanup(func() { clientWriteTimeout = originalTimeout })

	_, err := ClientFor(node).ApplyFiles(context.Background(), ApplyRequest{
		Ops: []FileOp{{Op: "remove", Path: "sites-available/app"}},
	})
	requireAgentError(t, err, http.StatusGatewayTimeout, "outcome is unknown")
}

func TestClientProbe(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/probe" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var request struct {
			Sockets []string `json:"sockets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(request.Sockets) != 2 || request.Sockets[0] != "127.0.0.1:8080" {
			http.Error(w, "unexpected sockets", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":{"127.0.0.1:8080":{"online":true,"latency":1.23},"unix:/run/php-fpm.sock":{"online":false,"latency":0}}}`))
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	results, err := ClientFor(node).Probe(context.Background(), []string{"127.0.0.1:8080", "unix:/run/php-fpm.sock"})
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.True(t, results["127.0.0.1:8080"].Online)
	assert.InDelta(t, 1.23, results["127.0.0.1:8080"].Latency, 0.0001)
	assert.False(t, results["unix:/run/php-fpm.sock"].Online)
}

func TestClientReadFile(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	const content = "server {\n    listen 80;\n}\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("path") != "sites-available/luci" {
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"content": content, "filepath": "/srv/nginx/sites-available/luci"})
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	gotContent, gotSHA, err := ClientFor(node).ReadFile(context.Background(), "sites-available/luci")
	require.NoError(t, err)
	assert.Equal(t, content, gotContent)
	sum := sha256.Sum256([]byte(content))
	assert.Equal(t, hex.EncodeToString(sum[:]), gotSHA)
}

func TestClientDoRejectsMissingNode(t *testing.T) {
	withTestSettings(t)
	err := ClientFor((*model.Node)(nil)).Do(context.Background(), http.MethodGet, "/api/agent/info", nil, nil, nil)
	requireAgentError(t, err, http.StatusBadGateway, "not available")
}

// TestClientRepeatedIdenticalWritesAreNotDropped reproduces the defect where
// the node replication loop guard treated a person repeating the same site or
// upstream operation as a replication cycle: the sixth byte-identical write
// within a minute was dropped, and the API reported the write as an unknown
// outcome (504). The dispatched user operations must reach the agent every
// time.
func TestClientRepeatedIdenticalWritesAreNotDropped(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/files/apply" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		received.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"changed":true,"ops":[{"op":"remove_link","path":"sites-enabled/app","result":"applied"}]}`))
	}))
	t.Cleanup(server.Close)
	node := newTestAgentNode(t, database, "agent", server.URL)

	// A per-run path keeps this loop guard key away from other tests.
	request := ApplyRequest{Ops: []FileOp{{
		Op:   "remove_link",
		Path: fmt.Sprintf("sites-enabled/app-%d", time.Now().UnixNano()),
	}}}
	for attempt := 1; attempt <= 8; attempt++ {
		_, err := ClientFor(node).ApplyFiles(context.Background(), request)
		require.NoError(t, err, "write %d of 8 was dropped", attempt)
	}
	assert.EqualValues(t, 8, received.Load())
}
