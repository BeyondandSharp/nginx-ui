package moduleapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nginxlog "github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
	cModel "github.com/uozi-tech/cosy/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// testConfig writes an app.ini that points the artifact at a throwaway nginx
// log directory, database and bleve index, and returns the paths it references.
type testConfig struct {
	dir     string
	conf    string
	db      string
	logPath string
}

func writeTestConfig(t *testing.T) testConfig {
	t.Helper()
	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	logDir := filepath.Join(dir, "logs")
	require.NoError(t, os.MkdirAll(nginxDir, 0o755))
	require.NoError(t, os.MkdirAll(logDir, 0o755))
	logPath := filepath.Join(logDir, "access.log")
	require.NoError(t, os.WriteFile(logPath, []byte(
		"127.0.0.1 - - [10/Oct/2025:13:55:36 +0800] \"GET /index.html HTTP/1.1\" 200 612 \"-\" \"curl/8.0\"\n",
	), 0o644))
	conf := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(conf, []byte(fmt.Sprintf(`[app]
PageSize  = 10
JwtSecret = log-store-moduleapi-test

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = logstore

[nginx]
ConfigDir      = %s
AccessLogPath  = %s
ErrorLogPath   = %s
LogDirWhiteList = %s
PIDPath        = %s

[nginx_log]
IndexingEnabled          = true
IndexPath                = %s
IncrementalIndexInterval = 60
`, nginxDir, logPath, filepath.Join(logDir, "error.log"), logDir,
		filepath.Join(dir, "nginx.pid"), filepath.Join(dir, "log-index"))), 0o644))
	return testConfig{dir: dir, conf: conf, db: filepath.Join(dir, "logstore.db"), logPath: logPath}
}

// openTestDatabase creates the schema the core would have applied. The daemon
// itself must not migrate, so every test that needs populated tables creates
// them here first.
func openTestDatabase(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(model.GenerateAllModel()...))
	return db
}

// schemaSnapshot returns the table definitions of the database. Comparing two
// snapshots proves the artifact opened the database without migrating it.
func schemaSnapshot(t *testing.T, path string) []string {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	rows, err := db.Raw("SELECT name, COALESCE(sql, '') AS sql FROM sqlite_master WHERE type = 'table' ORDER BY name").Rows()
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	snapshot := make([]string, 0)
	for rows.Next() {
		var name, definition string
		require.NoError(t, rows.Scan(&name, &definition))
		snapshot = append(snapshot, name+"\n"+definition)
	}
	require.NoError(t, rows.Err())
	return snapshot
}

// newTestServer builds a daemon server without the background jobs. The daemon
// integration test below covers the socket and lifecycle; these tests cover the
// HTTP action surface the core dispatches.
func newTestServer(t *testing.T, cfg testConfig) *Server {
	t.Helper()
	server, err := NewWithOptions(cfg.conf, Options{DisableScheduler: true, DisableConfigScan: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, server.Close())
		// The artifact registers the core models for its own process. Drop the
		// collection afterwards so the next test's cosy.InitDB starts from the
		// same empty set a fresh daemon process sees, instead of auto-migrating
		// with the previous test's registrations.
		cModel.ClearCollection()
	})
	return server
}

// serveAction runs one HTTP action through the daemon engine the way the core
// does and returns the decoded response.
func serveAction(t *testing.T, server *Server, method, path, query, body string) Response {
	t.Helper()
	return server.Serve(context.Background(), Params{
		Method: method, Path: path, Query: query, Body: body, User: 1,
	})
}

func TestDaemonOpensTheCoreDatabaseWithoutMigrations(t *testing.T) {
	cfg := writeTestConfig(t)
	db := openTestDatabase(t, cfg.db)
	// Drop a table the log service never reads. If the artifact ran AutoMigrate
	// it would recreate it, so the unchanged snapshot proves the daemon opened
	// the database without applying the core model set.
	require.NoError(t, db.Exec("DROP TABLE users").Error)
	before := schemaSnapshot(t, cfg.db)

	server := newTestServer(t, cfg)
	require.True(t, server.ServicesInitialized(), "the daemon must start the log services")
	require.False(t, server.SchedulerRunning(), "the test disabled the scheduler")
	require.Equal(t, int64(1), nginxlog.ServicesInitCount())

	require.Equal(t, before, schemaSnapshot(t, cfg.db), "the artifact must not migrate the core schema")
	require.NoError(t, server.Close())
	require.Nil(t, nginxlog.GetIndexer(), "Close must stop the service")
	require.Equal(t, before, schemaSnapshot(t, cfg.db), "shutdown must not migrate either")
}

func TestDaemonServesLogManagementAPI(t *testing.T) {
	cfg := writeTestConfig(t)
	db := openTestDatabase(t, cfg.db)
	require.NoError(t, db.Create(&model.User{
		Model: model.Model{ID: 1}, Name: "admin", Status: true,
	}).Error)
	server := newTestServer(t, cfg)

	// The searcher has no shard before the first index build, so drive one
	// asynchronous rebuild through the same action the UI calls.
	rebuild := serveAction(t, server, http.MethodPost, "/api/nginx_log/index/rebuild", "",
		`{"path":`+quoteJSON(cfg.logPath)+`}`)
	require.Equal(t, http.StatusOK, rebuild.Status, string(rebuild.Body))
	require.Contains(t, string(rebuild.Body), "Index rebuild started")
	waitForIndexedLog(t, server, cfg.logPath)

	list := serveAction(t, server, http.MethodGet, "/api/nginx_logs", "", "")
	require.Equal(t, http.StatusOK, list.Status, string(list.Body))
	var payload struct {
		Data []struct {
			Path        string `json:"path"`
			IndexStatus string `json:"index_status"`
		} `json:"data"`
		Summary struct {
			TotalFiles   int `json:"total_files"`
			IndexedFiles int `json:"indexed_files"`
		} `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(list.Body, &payload))
	var found bool
	for _, entry := range payload.Data {
		if entry.Path == cfg.logPath {
			found = true
			require.Equal(t, "indexed", entry.IndexStatus)
		}
	}
	require.True(t, found, "the log list must include the configured access log")
	require.Equal(t, 1, payload.Summary.IndexedFiles)

	search := serveAction(t, server, http.MethodPost, "/api/nginx_log/search", "",
		`{"log_path":`+quoteJSON(cfg.logPath)+`,"limit":10}`)
	require.Equal(t, http.StatusOK, search.Status, string(search.Body))
	var searchPayload struct {
		Entries []map[string]any `json:"entries"`
		Total   uint64           `json:"total"`
	}
	require.NoError(t, json.Unmarshal(search.Body, &searchPayload))
	require.NotNil(t, searchPayload.Entries)
	require.GreaterOrEqual(t, searchPayload.Total, uint64(1), "the rebuilt document must be searchable")

	preflight := serveAction(t, server, http.MethodGet, "/api/nginx_log/preflight",
		"log_path="+url.QueryEscape(cfg.logPath), "")
	require.Equal(t, http.StatusOK, preflight.Status, string(preflight.Body))
	var preflightPayload map[string]any
	require.NoError(t, json.Unmarshal(preflight.Body, &preflightPayload))
	require.Equal(t, true, preflightPayload["available"])
	require.Equal(t, "indexed", preflightPayload["index_status"])
	require.Contains(t, preflightPayload, "file_info")

	page := serveAction(t, server, http.MethodPost, "/api/nginx_log/page", "",
		`{"type":"access","path":`+quoteJSON(cfg.logPath)+`}`)
	require.Equal(t, http.StatusOK, page.Status, string(page.Body))
	require.Contains(t, string(page.Body), "GET /index.html")

	missing := serveAction(t, server, http.MethodGet, "/api/nginx_log/not-a-route", "", "")
	require.Equal(t, http.StatusNotFound, missing.Status)
}

// waitForIndexedLog polls the preflight endpoint until the asynchronous index
// build has published its shards and recorded the file as indexed.
func waitForIndexedLog(t *testing.T, server *Server, logPath string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last Response
	for time.Now().Before(deadline) {
		last = serveAction(t, server, http.MethodGet, "/api/nginx_log/preflight",
			"log_path="+url.QueryEscape(logPath), "")
		var payload struct {
			Available   bool   `json:"available"`
			IndexStatus string `json:"index_status"`
		}
		if last.Status == http.StatusOK && json.Unmarshal(last.Body, &payload) == nil &&
			payload.Available && payload.IndexStatus == "indexed" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("log %s was not indexed in time: status=%d body=%s", logPath, last.Status, last.Body)
}

func TestDaemonRestoresCallerContext(t *testing.T) {
	cfg := writeTestConfig(t)
	db := openTestDatabase(t, cfg.db)
	require.NoError(t, db.Create(&model.User{
		Model: model.Model{ID: 1}, Name: "admin", Status: true,
	}).Error)
	server := newTestServer(t, cfg)

	// A caller id that does not resolve must be rejected, exactly like the
	// nginx-management artifact.
	response := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nginx_logs", User: 999,
	})
	require.Equal(t, http.StatusForbidden, response.Status)

	// The read-only service-token rule is restored even though the log handlers
	// do not read it today; the dispatcher forwards it for parity.
	response = server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nginx_logs", User: 1, ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, response.Status)
}

// TestDaemonAdvancedIndexingToggleUsesTheProcessContext proves the enable
// handler starts the service under the daemon's process context, not the action
// request context, and that disabling stops it again.
func TestDaemonAdvancedIndexingToggleUsesTheProcessContext(t *testing.T) {
	cfg := writeTestConfig(t)
	db := openTestDatabase(t, cfg.db)
	require.NoError(t, db.Create(&model.User{
		Model: model.Model{ID: 1}, Name: "admin", Status: true,
	}).Error)
	server := newTestServer(t, cfg)
	require.True(t, server.ServicesInitialized())
	before := nginxlog.ServicesInitCount()

	disable := serveAction(t, server, http.MethodPost, "/api/nginx_log/settings/advanced_indexing/disable", "", "")
	require.Equal(t, http.StatusOK, disable.Status, string(disable.Body))
	require.False(t, server.ServicesInitialized(), "disabling must stop the services")

	enable := serveAction(t, server, http.MethodPost, "/api/nginx_log/settings/advanced_indexing/enable", "", "")
	require.Equal(t, http.StatusOK, enable.Status, string(enable.Body))
	require.True(t, server.ServicesInitialized(), "enabling must restart the services")
	require.Equal(t, before+1, nginxlog.ServicesInitCount())

	status := serveAction(t, server, http.MethodGet, "/api/nginx_log/settings/advanced_indexing/status", "", "")
	require.Equal(t, http.StatusOK, status.Status, string(status.Body))
	require.Contains(t, string(status.Body), `"enabled":true`)
}

func TestDaemonSocketLifecycleAndHealth(t *testing.T) {
	cfg := writeTestConfig(t)
	_ = openTestDatabase(t, cfg.db)
	server := newTestServer(t, cfg)
	socket := filepath.Join(t.TempDir(), "log-store.sock")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe(ctx, socket) }()
	waitForSocket(t, socket)

	client := unixClient(socket)
	health := getJSON(t, client, "/healthz")
	require.Equal(t, true, health["ok"])
	require.Equal(t, "daemon", health["runtime"])
	require.Equal(t, true, health["services"])
	require.Equal(t, false, health["scheduler"])

	// The daemon action answers with the same typed envelope the worker
	// artifacts use, so core DispatchLegacy can replay it unchanged.
	response := postAction(t, client, map[string]any{
		"action": "http",
		"params": map[string]any{"method": "GET", "path": "/api/nginx_logs"},
	})
	require.Equal(t, float64(http.StatusOK), response["status"])
	body, err := base64.StdEncoding.DecodeString(response["body"].(string))
	require.NoError(t, err)
	var list map[string]any
	require.NoError(t, json.Unmarshal(body, &list))
	require.Contains(t, list, "data")

	cancel()
	require.NoError(t, <-done)
	require.NoError(t, server.Close())
	_, err = os.Stat(socket)
	require.True(t, os.IsNotExist(err), "the daemon removes its socket on shutdown")
	require.Nil(t, nginxlog.GetIndexer(), "shutdown must stop the service")
}

func waitForSocket(t *testing.T, socket string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s did not become ready", socket)
}

func unixClient(socket string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", socket)
			},
		},
	}
}

func getJSON(t *testing.T, client *http.Client, path string) map[string]any {
	t.Helper()
	response, err := client.Get("http://unix" + path)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	payload := make(map[string]any)
	require.NoError(t, json.NewDecoder(response.Body).Decode(&payload))
	return payload
}

func postAction(t *testing.T, client *http.Client, payload map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	response, err := client.Post("http://unix/action", "application/json", strings.NewReader(string(raw)))
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	answer := make(map[string]any)
	require.NoError(t, json.NewDecoder(response.Body).Decode(&answer))
	return answer
}

func quoteJSON(value string) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(raw)
}
