package moduleapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// managementFixture is the file-backed controller database and nginx
// configuration tree the artifact reads from its own process.
type managementFixture struct {
	db  *gorm.DB
	dir string
}

// newManagementFixture creates a file-backed database because the artifact
// opens the controller database itself instead of sharing the test process's
// in-memory connection, and lays out the configuration files the read routes
// list.
func newManagementFixture(t *testing.T) (*managementFixture, string) {
	t.Helper()
	dir := t.TempDir()
	confDir := filepath.Join(dir, "nginx")
	for _, sub := range []string{
		"sites-available", "sites-enabled", "streams-available", "streams-enabled",
		"snippets", "conf.d",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(confDir, sub), 0o755))
	}

	write := func(name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(confDir, name), []byte(content), 0o644))
	}
	write("sites-available/example.com", "server {\n    listen 80;\n    server_name example.com;\n}\n")
	write("streams-available/app.conf", "server {\n    listen 9000;\n    proxy_pass 127.0.0.1:8080;\n}\n")
	write("snippets/artifact.conf", "# artifact snippet\n")
	write("conf.d/upstream-artifact.conf", "upstream artifact {\n    server 127.0.0.1:8080;\n}\n")
	write("nginx.conf", "events {}\nhttp {\n    include sites-enabled/*;\n}\n")
	for link, target := range map[string]string{
		"sites-enabled/example.com": "../sites-available/example.com",
		"streams-enabled/app.conf":  "../streams-available/app.conf",
	} {
		require.NoError(t, os.Symlink(target, filepath.Join(confDir, link)))
	}

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = nginx-management-moduleapi-test

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = nginxmanagement

[crypto]
Secret = 4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8

[nginx]
ConfigDir     = `+confDir+`
AccessLogPath = `+filepath.Join(confDir, "access.log")+`
ErrorLogPath  = `+filepath.Join(confDir, "error.log")+`
PIDPath       = `+filepath.Join(dir, "nginx.pid")+`
TestConfigCmd = true
ReloadCmd     = true
RestartCmd    = true

[node]
Name = nginx-management-moduleapi-test
Demo = false
`), 0o644))

	// The user record serializes its recovery codes with the crypto secret, so
	// the fixture must encrypt with the same secret the artifact reads from
	// app.ini.
	settings.CryptoSettings.Secret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "nginxmanagement.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(model.GenerateAllModel()...))
	require.NoError(t, db.Create(&model.User{
		Model: model.Model{ID: 1}, Name: "artifact-admin", Status: true,
	}).Error)
	return &managementFixture{db: db, dir: dir}, confPath
}

// schemaSnapshot returns the schema rows of the fixture database. The artifact
// must leave them untouched: it opens the existing database and never runs a
// migration.
func schemaSnapshot(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		Type string
		Name string
		SQL  string
	}
	require.NoError(t, db.Raw("SELECT type, name, sql FROM sqlite_master ORDER BY type, name").Scan(&rows).Error)
	snapshot := make([]string, 0, len(rows))
	for _, row := range rows {
		snapshot = append(snapshot, row.Type+" "+row.Name+" "+row.SQL)
	}
	return snapshot
}

func TestNewRequiresAReadableConfiguration(t *testing.T) {
	_, err := New("")
	require.Error(t, err)
	require.Contains(t, err.Error(), ConfigPathEnv)

	_, err = New(filepath.Join(t.TempDir(), "missing.ini"))
	require.Error(t, err)
}

// TestServerServesTheManagementAPI proves the artifact process can answer the
// migrated read handlers from a copy of the controller database and app.ini.
func TestServerServesTheManagementAPI(t *testing.T) {
	fixture, confPath := newManagementFixture(t)
	before := schemaSnapshot(t, fixture.db)

	server, err := New(confPath)
	require.NoError(t, err)

	sites := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/sites"})
	require.Equal(t, http.StatusOK, sites.Status, string(sites.Body))
	require.Contains(t, string(sites.Body), "example.com")

	streams := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/streams"})
	require.Equal(t, http.StatusOK, streams.Status, string(streams.Body))
	require.Contains(t, string(streams.Body), "app.conf")

	snippets := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/snippets"})
	require.Equal(t, http.StatusOK, snippets.Status, string(snippets.Body))
	require.Contains(t, string(snippets.Body), "artifact.conf")

	configs := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/configs"})
	require.Equal(t, http.StatusOK, configs.Status, string(configs.Body))
	require.Contains(t, string(configs.Body), "nginx.conf")

	config := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/config", Query: "path=nginx.conf",
	})
	require.Equal(t, http.StatusOK, config.Status, string(config.Body))
	require.Contains(t, string(config.Body), "events {}")

	// The managed upstream file is read from disk; the external block in the
	// scanned configuration is reported from the initial config scan.
	upstreams := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/upstreams"})
	require.Equal(t, http.StatusOK, upstreams.Status, string(upstreams.Body))
	require.Contains(t, string(upstreams.Body), `"artifact"`)

	ingresses := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/ingresses"})
	require.Equal(t, http.StatusOK, ingresses.Status, string(ingresses.Body))

	// The stateful and WebSocket routes stay core-owned and are not mounted
	// here.
	for _, path := range []string{
		"/api/site_navigation",
		"/api/site_navigation/status",
		"/api/upstream/availability",
		"/api/upstream/sockets",
	} {
		response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: path})
		require.Equal(t, http.StatusNotFound, response.Status,
			"%s must stay core-owned: %s", path, string(response.Body))
	}

	// The artifact applied no schema migration while serving the requests.
	require.Equal(t, before, schemaSnapshot(t, fixture.db))
}

// TestServerRestoresTheCallerForWrites proves the artifact rebuilds the
// authenticated user the handlers read through middleware.CurrentUser. The
// snippet writer resolves the caller before it touches the file, so a missing
// user would panic and answer 500 instead of creating the snippet.
func TestServerRestoresTheCallerForWrites(t *testing.T) {
	fixture, confPath := newManagementFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)

	response := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/snippets",
		Body: `{"file":"written.conf","content":"# written by the artifact\n"}`,
		User: 1,
	})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.FileExists(t, filepath.Join(fixture.dir, "nginx", "snippets", "written.conf"))
}

// TestServerUnknownPathAnswersNotFound keeps a misrouted action from looking
// successful.
func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	_, confPath := newManagementFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/module-api/nginx-management/unknown"})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
}
