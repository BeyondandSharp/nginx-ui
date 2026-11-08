package moduleapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// backupFixture is the file-backed controller database plus the app.ini and
// directories the backup and auto-backup handlers read. The artifact opens the
// database itself, so an in-memory test connection would not be visible.
type backupFixture struct {
	db         *gorm.DB
	confPath   string
	localJob   *model.AutoBackup
	s3Job      *model.AutoBackup
	storageDir string
}

// backupFixtureCryptoCfg keeps the seeded S3 credentials decryptable by the
// artifact: the serializer uses the crypto secret, so app.ini must carry the
// same value the fixture used when it wrote the row.
const backupFixtureCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

func newBackupFixture(t *testing.T) *backupFixture {
	t.Helper()
	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	storageDir := filepath.Join(dir, "backups")
	require.NoError(t, os.MkdirAll(nginxDir, 0o755))
	require.NoError(t, os.MkdirAll(storageDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "nginx.conf"), []byte("events {}\nhttp {}\n"), 0o644))

	previousCrypto := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = backupFixtureCryptoSecret
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousCrypto })

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = moduleapi-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = backupapi

[crypto]
Secret = `+backupFixtureCryptoSecret+`

[nginx]
ConfigDir     = `+nginxDir+`
AccessLogPath = `+filepath.Join(nginxDir, "access.log")+`
ErrorLogPath  = `+filepath.Join(nginxDir, "error.log")+`
PIDPath       = `+filepath.Join(dir, "nginx.pid")+`

[backup]
GrantedAccessPath = `+dir+`

[node]
Name = moduleapi-test
Demo = false
`), 0o644))

	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "backupapi.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AutoBackup{}))

	localJob := &model.AutoBackup{
		Name: "local-archive", BackupType: model.BackupTypeNginxAndNginxUI,
		StorageType: model.StorageTypeLocal, StoragePath: storageDir,
		CronExpression: "0 0 * * *", Enabled: true,
	}
	require.NoError(t, db.Create(localJob).Error)
	s3Job := &model.AutoBackup{
		Name: "s3-archive", BackupType: model.BackupTypeNginxAndNginxUI,
		StorageType: model.StorageTypeS3, StoragePath: "backups/",
		CronExpression: "0 1 * * *", Enabled: true,
		S3Endpoint: "https://s3.example.com", S3AccessKeyID: "s3-access-key",
		S3SecretAccessKey: "s3-secret-key", S3Bucket: "nginx-ui", S3Region: "us-east-1",
	}
	require.NoError(t, db.Create(s3Job).Error)

	return &backupFixture{
		db: db, confPath: confPath, localJob: localJob, s3Job: s3Job, storageDir: storageDir,
	}
}

// schemaSnapshot returns the schema rows of the fixture database. The artifact
// must leave them untouched: it opens the existing database and never runs a
// migration.
func backupSchemaSnapshot(t *testing.T, db *gorm.DB) []string {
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

// TestServerServesTheAutoBackupAndBackupAPI proves the artifact process can
// answer the migrated handlers from a copy of the controller database and
// app.ini, and that it applies no schema change while doing so.
func TestServerServesTheAutoBackupAndBackupAPI(t *testing.T) {
	fixture := newBackupFixture(t)
	before := backupSchemaSnapshot(t, fixture.db)

	server, err := New(fixture.confPath)
	require.NoError(t, err)

	// The list is answered through the auto-backup storage provider, exactly
	// like the core, and hides the S3 credentials from a read-only token.
	list := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/auto_backup"})
	require.Equal(t, http.StatusOK, list.Status, string(list.Body))
	var listPayload struct {
		Data []struct {
			ID   uint64 `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body, &listPayload))
	require.Len(t, listPayload.Data, 2)

	filtered := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/auto_backup", Query: "name=s3",
	})
	require.Equal(t, http.StatusOK, filtered.Status, string(filtered.Body))
	require.NoError(t, json.Unmarshal(filtered.Body, &listPayload))
	require.Len(t, listPayload.Data, 1)
	require.Equal(t, fixture.s3Job.Name, listPayload.Data[0].Name)

	readOnly := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/auto_backup", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, readOnly.Status, string(readOnly.Body))
	require.NotContains(t, string(readOnly.Body), "s3-access-key")
	require.NotContains(t, string(readOnly.Body), "s3-secret-key")
	require.NotContains(t, string(readOnly.Body), `"s3_access_key_id"`)

	detail := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/auto_backup/1",
	})
	require.Equal(t, http.StatusOK, detail.Status, string(detail.Body))
	require.Contains(t, string(detail.Body), fixture.localJob.Name)

	// Creating through the artifact writes through the provider, so the row
	// carries the provider's version field.
	createBody := `{"name":"artifact-created","backup_type":"nginx_and_nginx_ui",` +
		`"storage_type":"local","storage_path":` + quoteJSON(fixture.storageDir) + `,` +
		`"cron_expression":"0 3 * * *","enabled":false}`
	created := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/auto_backup", Body: createBody,
	})
	require.Equal(t, http.StatusOK, created.Status, string(created.Body))
	require.Contains(t, string(created.Body), "artifact-created")
	var row model.AutoBackup
	require.NoError(t, fixture.db.Where("name = ?", "artifact-created").First(&row).Error)
	require.Equal(t, uint64(1), row.Version)

	// The archive download answers the ZIP the in-core handler produced,
	// base64 encoded by the worker envelope at the transport layer.
	archive := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/backup"})
	require.Equal(t, http.StatusOK, archive.Status, string(archive.Body))
	require.Contains(t, archive.ContentType, "application/zip")
	require.Contains(t, archive.Headers["Content-Disposition"], "attachment")
	require.NotEmpty(t, archive.Headers["X-Backup-Security"])
	require.True(t, strings.HasPrefix(string(archive.Body), "PK"), "the backup body must be a zip archive")

	// The artifact applied no schema migration while serving the requests.
	require.Equal(t, before, backupSchemaSnapshot(t, fixture.db))
}

// TestServerNeverMountsRestore pins the ownership boundary: the artifact engine
// has no restore route, so a dispatched restore action is a 404.
func TestServerNeverMountsRestore(t *testing.T) {
	fixture := newBackupFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	for _, path := range []string{"/api/restore", "/api/setup/restore"} {
		response := server.Serve(context.Background(), Params{Method: http.MethodPost, Path: path})
		require.Equal(t, http.StatusNotFound, response.Status, "%s: %s", path, response.Body)
	}
}

// TestServerUnknownPathAnswersNotFound keeps a misrouted action from looking
// successful.
func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	fixture := newBackupFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/module-api/backup/unknown"})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
}

// quoteJSON encodes one string as a JSON literal for the request bodies above.
func quoteJSON(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(encoded)
}
