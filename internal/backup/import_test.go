package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// importTestSourceSchema is the shape of the 2.9.5 backup database: no
// declared foreign keys, fewer columns and fewer tables than the controller.
const importTestSourceSchema = `
CREATE TABLE users (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	name TEXT,
	password TEXT,
	status NUMERIC DEFAULT 1,
	otp_secret BLOB,
	recovery_codes TEXT,
	language TEXT
);
CREATE TABLE sites (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	path TEXT,
	description TEXT,
	advanced NUMERIC,
	sync_node_ids TEXT,
	remote_enabled NUMERIC,
	dns_records TEXT
);
CREATE TABLE certs (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	name TEXT,
	domains TEXT,
	filename TEXT,
	ssl_certificate_path TEXT,
	ssl_certificate_key_path TEXT,
	fingerprint TEXT,
	auto_cert INTEGER,
	challenge_method TEXT,
	dns_credential_id INTEGER,
	acme_user_id INTEGER,
	key_type TEXT,
	log TEXT,
	resource TEXT,
	sync_node_ids TEXT
);
CREATE TABLE acme_users (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	name TEXT,
	email TEXT,
	ca_dir TEXT,
	registration TEXT,
	key TEXT,
	proxy TEXT
);
CREATE TABLE dns_credentials (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	name TEXT,
	config TEXT,
	provider TEXT,
	provider_code TEXT
);
CREATE TABLE site_configs (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	site_key TEXT,
	site_name TEXT,
	site_id INTEGER,
	site_index INTEGER,
	host TEXT,
	port INTEGER,
	scheme TEXT
);
CREATE TABLE config_backups (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	name TEXT,
	filepath TEXT,
	content TEXT
);
CREATE TABLE external_notifies (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	type TEXT,
	description TEXT,
	language TEXT,
	config TEXT,
	levels TEXT,
	enabled NUMERIC
);
CREATE TABLE nodes (
	id INTEGER PRIMARY KEY,
	name TEXT,
	token TEXT
);
CREATE TABLE auth_tokens (
	id INTEGER PRIMARY KEY,
	user_id INTEGER,
	token TEXT
);
CREATE TABLE migrations (
	id TEXT PRIMARY KEY,
	applied_at TEXT
);
CREATE TABLE legacy_widgets (
	id INTEGER PRIMARY KEY,
	name TEXT
);
`

func importTestControllerDatabase(t *testing.T) *gorm.DB {
	t.Helper()
	database, err := gorm.Open(
		sqlite.Open(testdb.DSN(t, "controller")),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)},
	)
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(model.GenerateAllModel()...))
	previous := model.UseDB()
	model.Use(database)
	t.Cleanup(func() {
		model.Use(previous)
	})
	return database
}

func importTestSourceDatabase(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "database.db")
	database, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = database.Close()
	})
	_, err = database.Exec(importTestSourceSchema)
	require.NoError(t, err)
	return path, database
}

func importTestExec(t *testing.T, database *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		_, err := database.Exec(statement)
		require.NoError(t, err, statement)
	}
}

func importTestControllerExec(t *testing.T, database *gorm.DB, statement string, values ...any) {
	t.Helper()
	require.NoError(t, database.Exec(statement, values...).Error, statement)
}

func importTestTableResult(t *testing.T, result ImportResult, table string) ImportTableResult {
	t.Helper()
	for _, tableResult := range result.Tables {
		if tableResult.Table == table {
			return tableResult
		}
	}
	t.Fatalf("table %q was not processed; processed tables: %v", table, importTestTableNames(result))
	return ImportTableResult{}
}

func importTestTableNames(result ImportResult) []string {
	names := make([]string, 0, len(result.Tables))
	for _, tableResult := range result.Tables {
		names = append(names, tableResult.Table)
	}
	return names
}

func importTestCount(t *testing.T, database *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	require.NoError(t, database.Raw("SELECT COUNT(*) FROM "+importQuoteIdentifier(table)).Row().Scan(&count))
	return count
}

func importTestReadString(t *testing.T, database *gorm.DB, query string, values ...any) string {
	t.Helper()
	var value sql.NullString
	require.NoError(t, database.Raw(query, values...).Row().Scan(&value))
	require.True(t, value.Valid)
	return value.String
}

func importTestReadInt(t *testing.T, database *gorm.DB, query string, values ...any) int64 {
	t.Helper()
	var value int64
	require.NoError(t, database.Raw(query, values...).Row().Scan(&value))
	return value
}

func TestImportKeepsControllerRowOnCaseInsensitiveUserNameConflict(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestControllerExec(t, controller,
		`INSERT INTO users (name, password, status) VALUES (?, ?, ?)`,
		"beyondandsharp", "controller-password", 1)
	importTestExec(t, source,
		`INSERT INTO users (id, name, password, status) VALUES (5, 'BeyondandSharp', 'source-password', 1)`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	users := importTestTableResult(t, result, "users")
	assert.Equal(t, 0, users.Inserted)
	assert.Equal(t, 1, users.Skipped)
	assert.Equal(t, 0, users.Failed)
	require.Len(t, users.Notes, 1)
	assert.Contains(t, users.Notes[0], "name=BeyondandSharp")
	assert.Contains(t, users.Notes[0], "beyondandsharp")

	assert.Equal(t, int64(1), importTestCount(t, controller, "users"))
	assert.Equal(t, "beyondandsharp", importTestReadString(t, controller, `SELECT name FROM users`))
	assert.Equal(t, "controller-password", importTestReadString(t, controller, `SELECT password FROM users`))
}

func TestImportRemapsForeignKeysToNewIDs(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO sites (id, path) VALUES (7, '/etc/nginx/sites-available/remap.example.com')`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme)
			VALUES (3, 'remap.example.com', 'remap.example.com', 7, 0, 'remap.example.com:80', 80, 'http')`,
		`INSERT INTO acme_users (id, name, email, ca_dir) VALUES (4, 'ACME', 'ops@example.com', 'https://acme.example/directory')`,
		`INSERT INTO dns_credentials (id, name, provider_code) VALUES (9, 'DNS', 'cloudflare')`,
		`INSERT INTO certs (id, name, domains, dns_credential_id, acme_user_id, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (20, 'remap.example.com', '["remap.example.com"]', 9, 4,
				'/etc/nginx/ssl/remap/fullchain.cer', '/etc/nginx/ssl/remap/private.key')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	assert.Equal(t, 1, importTestTableResult(t, result, "sites").Inserted)
	assert.Equal(t, 1, importTestTableResult(t, result, "site_configs").Inserted)
	assert.Equal(t, 1, importTestTableResult(t, result, "certs").Inserted)

	controllerSiteID := importTestReadInt(t, controller,
		`SELECT id FROM sites WHERE path = ?`, "/etc/nginx/sites-available/remap.example.com")
	require.NotZero(t, controllerSiteID)
	assert.Equal(t, controllerSiteID, importTestReadInt(t, controller,
		`SELECT site_id FROM site_configs WHERE site_key = ?`, "remap.example.com"))

	controllerAcmeID := importTestReadInt(t, controller,
		`SELECT id FROM acme_users WHERE email = ?`, "ops@example.com")
	controllerDNSID := importTestReadInt(t, controller,
		`SELECT id FROM dns_credentials WHERE name = ?`, "DNS")
	require.NotZero(t, controllerAcmeID)
	require.NotZero(t, controllerDNSID)

	var certAcmeID, certDNSID int64
	require.NoError(t, controller.Raw(
		`SELECT acme_user_id, dns_credential_id FROM certs WHERE name = ?`, "remap.example.com").
		Row().Scan(&certAcmeID, &certDNSID))
	assert.Equal(t, controllerAcmeID, certAcmeID)
	assert.Equal(t, controllerDNSID, certDNSID)
}

func TestImportChildOfSkippedParentAttachesToExistingControllerRow(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestControllerExec(t, controller,
		`INSERT INTO sites (id, path) VALUES (10, '/etc/nginx/sites-available/existing.example.com')`)
	importTestExec(t, source,
		`INSERT INTO sites (id, path) VALUES (7, '/etc/nginx/sites-available/existing.example.com')`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme)
			VALUES (3, 'existing.example.com', 'existing.example.com', 7, 0, 'existing.example.com:80', 80, 'http')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	sites := importTestTableResult(t, result, "sites")
	assert.Equal(t, 0, sites.Inserted)
	assert.Equal(t, 1, sites.Skipped)
	assert.Equal(t, 0, sites.Failed)
	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 1, siteConfigs.Inserted)
	assert.Equal(t, 0, siteConfigs.Failed)

	assert.Equal(t, int64(10), importTestReadInt(t, controller,
		`SELECT site_id FROM site_configs WHERE site_key = ?`, "existing.example.com"))
}

func TestImportReportsChildOfMissingParentAsFailed(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// The site of this configuration is not part of the backup.
	importTestExec(t, source,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme)
			VALUES (3, 'orphan.example.com', 'orphan.example.com', 99, 0, 'orphan.example.com:80', 80, 'http')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 0, siteConfigs.Inserted)
	assert.Equal(t, 1, siteConfigs.Failed)
	require.Len(t, siteConfigs.Notes, 1)
	assert.Contains(t, siteConfigs.Notes[0], "site_id")
	assert.Equal(t, int64(0), importTestCount(t, controller, "site_configs"))
}

func TestImportFailsRowWithRequiredTargetColumnMissingFromBackup(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// cert_deploy_targets.name and .kind are NOT NULL without a default in the
	// controller schema; this legacy shape has neither.
	importTestExec(t, source,
		`CREATE TABLE cert_deploy_targets (id INTEGER PRIMARY KEY, config TEXT)`,
		`INSERT INTO cert_deploy_targets (id, config) VALUES (1, '{}')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	targets := importTestTableResult(t, result, "cert_deploy_targets")
	assert.Equal(t, 0, targets.Inserted)
	assert.Equal(t, 1, targets.Failed)
	require.NotEmpty(t, targets.Notes)
	assert.Contains(t, targets.Notes[0], "required")
	assert.Equal(t, int64(0), importTestCount(t, controller, "cert_deploy_targets"))
}

func TestImportIgnoresExcludedAndSourceOnlyTables(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO nodes (id, name, token) VALUES (1, 'edge', 'token')`,
		`INSERT INTO auth_tokens (id, user_id, token) VALUES (1, 1, 'token')`,
		`INSERT INTO migrations (id, applied_at) VALUES ('1', '2026-01-01')`,
		`INSERT INTO legacy_widgets (id, name) VALUES (1, 'widget')`,
		`INSERT INTO users (id, name, password) VALUES (2, 'imported-user', 'hash')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	for _, excluded := range []string{"nodes", "auth_tokens", "migrations", "legacy_widgets"} {
		for _, processed := range importTestTableNames(result) {
			assert.NotEqual(t, excluded, processed, "excluded table %s must not be processed", excluded)
		}
	}
	assert.Equal(t, int64(0), importTestCount(t, controller, "nodes"))
	assert.Equal(t, int64(0), importTestCount(t, controller, "auth_tokens"))
	assert.Equal(t, int64(1), importTestCount(t, controller, "users"))
}

func TestImportNeverModifiesExistingRows(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestControllerExec(t, controller,
		`INSERT INTO users (id, name, password, status) VALUES (1, 'controller-user', 'controller-password', 1)`)
	importTestControllerExec(t, controller,
		`INSERT INTO sites (id, path) VALUES (2, '/etc/nginx/sites-available/kept.example.com')`)
	importTestExec(t, source,
		`INSERT INTO users (id, name, password, status) VALUES (5, 'source-user', 'source-password', 1)`,
		`INSERT INTO sites (id, path) VALUES (7, '/etc/nginx/sites-available/imported.example.com')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	assert.Equal(t, 1, importTestTableResult(t, result, "users").Inserted)
	assert.Equal(t, 1, importTestTableResult(t, result, "sites").Inserted)

	assert.Equal(t, "controller-user", importTestReadString(t, controller,
		`SELECT name FROM users WHERE id = 1`))
	assert.Equal(t, "controller-password", importTestReadString(t, controller,
		`SELECT password FROM users WHERE id = 1`))
	assert.Equal(t, "/etc/nginx/sites-available/kept.example.com", importTestReadString(t, controller,
		`SELECT path FROM sites WHERE id = 2`))
	assert.Equal(t, int64(2), importTestCount(t, controller, "users"))
	assert.Equal(t, int64(2), importTestCount(t, controller, "sites"))
}

func TestImportClearsEncryptedColumnsAndSyncNodeIDs(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO users (id, name, password, otp_secret, recovery_codes)
			VALUES (1, 'clear-user', 'hash', X'01020304', 'ciphertext-recovery')`,
		`INSERT INTO certs (id, name, resource, sync_node_ids)
			VALUES (2, 'clear.example.com', '{"certificate":"x"}', '[1,2]')`,
		`INSERT INTO acme_users (id, name, email, ca_dir, key) VALUES (3, 'ACME', 'ops@example.com', 'https://acme.example/directory', 'acme-key')`,
		`INSERT INTO dns_credentials (id, name, config, provider_code) VALUES (4, 'DNS', 'dns-secret', 'cloudflare')`,
		`INSERT INTO external_notifies (id, type, description, language, config)
			VALUES (5, 'webhook', 'notify', 'en', 'notify-secret')`,
		`INSERT INTO sites (id, path, sync_node_ids) VALUES (6, '/etc/nginx/sites-available/clear.example.com', '[7,8]')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	for _, tableColumn := range []string{
		"users.otp_secret",
		"users.recovery_codes",
		"certs.resource",
		"acme_users.key",
		"dns_credentials.config",
		"external_notifies.config",
	} {
		assert.Contains(t, result.ClearedColumns, tableColumn)
	}
	for _, tableColumn := range []string{
		"nodes.encrypted_legacy_secret",
		"auto_backups.s3_access_key_id",
	} {
		assert.NotContains(t, result.ClearedColumns, tableColumn)
	}

	for _, statement := range []string{
		`SELECT COUNT(*) FROM users WHERE otp_secret IS NOT NULL OR recovery_codes IS NOT NULL`,
		`SELECT COUNT(*) FROM certs WHERE resource IS NOT NULL`,
		`SELECT COUNT(*) FROM acme_users WHERE key IS NOT NULL`,
		`SELECT COUNT(*) FROM dns_credentials WHERE config IS NOT NULL`,
		`SELECT COUNT(*) FROM external_notifies WHERE config IS NOT NULL`,
	} {
		assert.Equal(t, int64(0), importTestReadInt(t, controller, statement), statement)
	}

	assert.Equal(t, "[]", importTestReadString(t, controller,
		`SELECT sync_node_ids FROM certs WHERE name = ?`, "clear.example.com"))
	assert.Equal(t, "[]", importTestReadString(t, controller,
		`SELECT sync_node_ids FROM sites WHERE path = ?`, "/etc/nginx/sites-available/clear.example.com"))
}

func TestImportCopiesCertificateFilesAddOnly(t *testing.T) {
	importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	nginxDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "ssl", "imported"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "ssl", "imported", "fullchain.cer"), []byte("imported-certificate"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "ssl", "imported", "private.key"), []byte("imported-key"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "ssl", "existing"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "ssl", "existing", "fullchain.cer"), []byte("source-existing"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "ssl", "existing", "private.key"), []byte("source-existing-key"), 0o600))

	confDir := t.TempDir()
	previousConfDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = confDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = previousConfDir
	})
	require.NoError(t, os.MkdirAll(filepath.Join(confDir, "ssl", "existing"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(confDir, "ssl", "existing", "fullchain.cer"), []byte("controller-existing"), 0o644))

	importTestExec(t, source,
		`INSERT INTO certs (id, name, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (1, 'imported', '/etc/nginx/ssl/imported/fullchain.cer', '/etc/nginx/ssl/imported/private.key')`,
		`INSERT INTO certs (id, name, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (2, 'existing', '/etc/nginx/ssl/existing/fullchain.cer', '/etc/nginx/ssl/existing/private.key')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath, NginxDir: nginxDir})
	require.NoError(t, err)
	assert.Equal(t, 2, importTestTableResult(t, result, "certs").Inserted)

	importedCertificate := filepath.Join(confDir, "ssl", "imported", "fullchain.cer")
	importedKey := filepath.Join(confDir, "ssl", "imported", "private.key")
	existingCertificate := filepath.Join(confDir, "ssl", "existing", "fullchain.cer")
	existingKey := filepath.Join(confDir, "ssl", "existing", "private.key")
	assert.Contains(t, result.CertFiles.Copied, importedCertificate)
	assert.Contains(t, result.CertFiles.Copied, importedKey)
	assert.Contains(t, result.CertFiles.Copied, existingKey)
	assert.Contains(t, result.CertFiles.Skipped, existingCertificate)
	assert.Empty(t, result.CertFiles.Failed)

	content, err := os.ReadFile(importedCertificate)
	require.NoError(t, err)
	assert.Equal(t, "imported-certificate", string(content))
	content, err = os.ReadFile(importedKey)
	require.NoError(t, err)
	assert.Equal(t, "imported-key", string(content))
	content, err = os.ReadFile(existingCertificate)
	require.NoError(t, err)
	assert.Equal(t, "controller-existing", string(content), "an existing controller file must never be overwritten")
	content, err = os.ReadFile(existingKey)
	require.NoError(t, err)
	assert.Equal(t, "source-existing-key", string(content))
}

func TestImportRejectsCertificatePathTraversal(t *testing.T) {
	importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	nginxDir := t.TempDir()
	outsideDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outsideDir, "secret.pem"), []byte("outside"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "ssl"), 0o755))
	require.NoError(t, os.Symlink(outsideDir, filepath.Join(nginxDir, "ssl", "escape")))

	confDir := t.TempDir()
	previousConfDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = confDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = previousConfDir
	})

	importTestExec(t, source,
		`INSERT INTO certs (id, name, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (1, 'escape', '/etc/nginx/ssl/escape/secret.pem', '')`,
		`INSERT INTO certs (id, name, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (2, 'dotdot', '../../outside.pem', '/etc/nginx/ssl/../../outside.pem')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath, NginxDir: nginxDir})
	require.NoError(t, err)
	assert.Equal(t, 2, importTestTableResult(t, result, "certs").Inserted)
	assert.Empty(t, result.CertFiles.Copied)
	require.Len(t, result.CertFiles.Failed, 3)

	escaped := filepath.Join(confDir, "ssl", "escape", "secret.pem")
	_, err = os.Lstat(escaped)
	assert.True(t, os.IsNotExist(err), "a symlink escape must not create %s", escaped)
	_, err = os.Lstat(filepath.Join(confDir, "outside.pem"))
	assert.True(t, os.IsNotExist(err))
	_, err = os.Lstat(filepath.Join(confDir, "..", "outside.pem"))
	assert.True(t, os.IsNotExist(err))
}

func TestImportRollsBackOnInfrastructureError(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// A trigger on an early table would not prove the rollback, so fail on
	// site_configs: certs, dns_credentials and sites are inserted before it.
	importTestControllerExec(t, controller,
		`CREATE TRIGGER import_test_fail AFTER INSERT ON site_configs
			BEGIN
				INSERT INTO import_test_missing_table (id) VALUES (1);
			END`)

	importTestExec(t, source,
		`INSERT INTO certs (id, name) VALUES (1, 'rollback.example.com')`,
		`INSERT INTO sites (id, path) VALUES (2, '/etc/nginx/sites-available/rollback.example.com')`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme)
			VALUES (3, 'rollback.example.com', 'rollback.example.com', 2, 0, 'rollback.example.com:80', 80, 'http')`)
	require.NoError(t, source.Close())

	_, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.Error(t, err)
	assert.Equal(t, int64(0), importTestCount(t, controller, "certs"))
	assert.Equal(t, int64(0), importTestCount(t, controller, "sites"))
	assert.Equal(t, int64(0), importTestCount(t, controller, "site_configs"))
}
