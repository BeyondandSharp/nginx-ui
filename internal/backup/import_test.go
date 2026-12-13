package backup

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	dns_records TEXT,
	dns_domain_id INTEGER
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
	sync_node_ids TEXT,
	delegated_node_id INTEGER,
	delegated_config_name TEXT,
	remote_ssl_certificate_path TEXT,
	remote_ssl_certificate_key_path TEXT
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
CREATE TABLE dns_domains (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	domain TEXT,
	dns_credential_id INTEGER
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
	scheme TEXT,
	health_check_alert TEXT,
	health_check_config TEXT,
	probe_config TEXT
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

func TestImportSetsDanglingNullableForeignKeyToNull(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// The site of this configuration is not part of the backup at all.
	importTestExec(t, source,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme)
			VALUES (3, 'orphan.example.com', 'orphan.example.com', 99, 0, 'orphan.example.com:80', 80, 'http')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 1, siteConfigs.Inserted)
	assert.Equal(t, 0, siteConfigs.Failed)
	require.Len(t, siteConfigs.Notes, 1)
	assert.Contains(t, siteConfigs.Notes[0], "site_id=99 references missing sites id 99, set to NULL")
	assert.Equal(t, int64(1), importTestCount(t, controller, "site_configs"))
	assert.Equal(t, int64(1), importTestReadInt(t, controller,
		`SELECT COUNT(*) FROM site_configs WHERE site_id IS NULL`), "a dangling nullable reference must be cleared")
}

func TestImportFailsDanglingNotNullForeignKey(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// dns_credentials is empty, so this NOT NULL reference is dangling.
	importTestExec(t, source,
		`INSERT INTO dns_domains (id, domain, dns_credential_id) VALUES (1, 'dangling.example.com', 7)`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	domains := importTestTableResult(t, result, "dns_domains")
	assert.Equal(t, 0, domains.Inserted)
	assert.Equal(t, 1, domains.Failed)
	require.Len(t, domains.Notes, 1)
	assert.Contains(t, domains.Notes[0], "NOT NULL")
	assert.Equal(t, int64(0), importTestCount(t, controller, "dns_domains"))
}

func TestImportFailsChildWhenParentRowFailed(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// The dns_domains row fails because its own NOT NULL reference dangles, so
	// the site that references the row must fail instead of pointing at nothing.
	importTestExec(t, source,
		`INSERT INTO dns_domains (id, domain, dns_credential_id) VALUES (5, 'failed.example.com', 99)`,
		`INSERT INTO sites (id, path, dns_domain_id) VALUES (7, '/etc/nginx/sites-available/failed.example.com', 5)`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	assert.Equal(t, 1, importTestTableResult(t, result, "dns_domains").Failed)
	sites := importTestTableResult(t, result, "sites")
	assert.Equal(t, 0, sites.Inserted)
	assert.Equal(t, 1, sites.Failed)
	require.Len(t, sites.Notes, 1)
	assert.Contains(t, sites.Notes[0], "which was not imported")
	assert.Equal(t, int64(0), importTestCount(t, controller, "sites"))
}

func TestImportRemapsSiteDNSDomainID(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO dns_credentials (id, name, provider_code) VALUES (9, 'DNS', 'cloudflare')`,
		`INSERT INTO dns_domains (id, domain, dns_credential_id) VALUES (3, 'remap.example.com', 9)`,
		`INSERT INTO sites (id, path, dns_domain_id) VALUES (7, '/etc/nginx/sites-available/dns.example.com', 3)`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	assert.Equal(t, 1, importTestTableResult(t, result, "sites").Inserted)

	domainID := importTestReadInt(t, controller,
		`SELECT id FROM dns_domains WHERE domain = ?`, "remap.example.com")
	require.NotZero(t, domainID)
	assert.NotEqual(t, int64(3), domainID)
	assert.Equal(t, domainID, importTestReadInt(t, controller,
		`SELECT dns_domain_id FROM sites WHERE path = ?`, "/etc/nginx/sites-available/dns.example.com"))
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

func TestImportRewritesCertificatePathsToControllerDirectory(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	nginxDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "ssl", "rewrite"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "ssl", "rewrite", "fullchain.cer"), []byte("certificate"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "ssl", "rewrite", "private.key"), []byte("private"), 0o600))

	confDir := t.TempDir()
	previousConfDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = confDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = previousConfDir
	})

	importTestExec(t, source,
		`INSERT INTO certs (id, name, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (1, 'rewrite.example.com', '/etc/nginx/ssl/rewrite/fullchain.cer', '/etc/nginx/ssl/rewrite/private.key')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath, NginxDir: nginxDir})
	require.NoError(t, err)
	certs := importTestTableResult(t, result, "certs")
	assert.Equal(t, 1, certs.Inserted)
	assert.Contains(t, strings.Join(certs.Notes, " "), "rewritten")

	expectedCertificate := filepath.Join(confDir, "ssl", "rewrite", "fullchain.cer")
	expectedKey := filepath.Join(confDir, "ssl", "rewrite", "private.key")
	assert.Equal(t, expectedCertificate, importTestReadString(t, controller,
		`SELECT ssl_certificate_path FROM certs WHERE name = ?`, "rewrite.example.com"))
	assert.Equal(t, expectedKey, importTestReadString(t, controller,
		`SELECT ssl_certificate_key_path FROM certs WHERE name = ?`, "rewrite.example.com"))
	assert.Contains(t, result.CertFiles.Copied, expectedCertificate)
	assert.Contains(t, result.CertFiles.Copied, expectedKey)
	content, err := os.ReadFile(expectedCertificate)
	require.NoError(t, err)
	assert.Equal(t, "certificate", string(content))
}

func TestImportRejectsCertificateOutsideSSLDirectory(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	nginxDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "conf.d"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "conf.d", "x.conf"), []byte("server {}"), 0o644))

	confDir := t.TempDir()
	previousConfDir := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = confDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = previousConfDir
	})

	importTestExec(t, source,
		`INSERT INTO certs (id, name, ssl_certificate_path, ssl_certificate_key_path)
			VALUES (1, 'outside.example.com', '/etc/nginx/conf.d/x.conf', '/etc/nginx/conf.d/x.key')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath, NginxDir: nginxDir})
	require.NoError(t, err)
	assert.Equal(t, 1, importTestTableResult(t, result, "certs").Inserted)
	// Unresolvable paths keep the stored value; only the file copy is refused.
	assert.Equal(t, "/etc/nginx/conf.d/x.conf", importTestReadString(t, controller,
		`SELECT ssl_certificate_path FROM certs WHERE name = ?`, "outside.example.com"))
	assert.Empty(t, result.CertFiles.Copied)
	require.Len(t, result.CertFiles.Failed, 2)

	_, err = os.Lstat(filepath.Join(confDir, "conf.d"))
	assert.True(t, os.IsNotExist(err), "nothing may be created outside the ssl directory")
	_, err = os.Lstat(filepath.Join(confDir, "conf.d", "x.conf"))
	assert.True(t, os.IsNotExist(err))
}

func TestImportRemapsAccessListReferences(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestControllerExec(t, controller,
		`INSERT INTO access_lists (id, name, slug, rules, fallback) VALUES (10, 'Controller', 'existing', '[]', 'deny')`)
	importTestExec(t, source,
		`CREATE TABLE access_lists (id INTEGER PRIMARY KEY, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME, name TEXT, slug TEXT, rules TEXT, fallback TEXT)`,
		`INSERT INTO access_lists (id, name, slug, rules, fallback) VALUES (101, 'A', 'a', '[]', 'deny')`,
		`INSERT INTO access_lists (id, name, slug, rules, fallback) VALUES (102, 'B', 'b', '[{"type":"ref","ref_id":101}]', 'deny')`,
		`INSERT INTO access_lists (id, name, slug, rules, fallback) VALUES (103, 'Existing', 'existing', '[]', 'deny')`,
		`INSERT INTO access_lists (id, name, slug, rules, fallback) VALUES (104, 'C', 'c', '[{"type":"ref","ref_id":103}]', 'deny')`,
		`INSERT INTO access_lists (id, name, slug, rules, fallback) VALUES (105, 'Broken', 'broken', '[{"type":"ref","ref_id":99}]', 'deny')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	accessLists := importTestTableResult(t, result, "access_lists")
	assert.Equal(t, 3, accessLists.Inserted)
	assert.Equal(t, 1, accessLists.Skipped)
	assert.Equal(t, 1, accessLists.Failed)
	assert.Contains(t, strings.Join(accessLists.Notes, " "), "ref_id=99 references missing access_lists id 99")

	aID := importTestReadInt(t, controller, `SELECT id FROM access_lists WHERE slug = ?`, "a")
	require.NotZero(t, aID)
	assert.NotEqual(t, int64(101), aID)
	bRules := importTestReadString(t, controller, `SELECT rules FROM access_lists WHERE slug = ?`, "b")
	assert.Contains(t, bRules, `"ref_id":`+strconv.FormatInt(aID, 10))
	assert.NotContains(t, bRules, `"ref_id":101`)
	cRules := importTestReadString(t, controller, `SELECT rules FROM access_lists WHERE slug = ?`, "c")
	assert.Contains(t, cRules, `"ref_id":10`)
	assert.Equal(t, int64(0), importTestReadInt(t, controller,
		`SELECT COUNT(*) FROM access_lists WHERE slug = ?`, "broken"))
}

func TestImportRemapsIngressJSONReferences(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`CREATE TABLE ingresses (id INTEGER PRIMARY KEY, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME, name TEXT, owner TEXT, external_id TEXT, labels TEXT, spec TEXT, generation INTEGER, status TEXT, site_path TEXT, namespace_id INTEGER)`,
		`INSERT INTO dns_credentials (id, name, provider_code) VALUES (9, 'DNS', 'cloudflare')`,
		`INSERT INTO acme_users (id, name, email, ca_dir) VALUES (4, 'ACME', 'ops@example.com', 'https://acme.example/directory')`,
		`INSERT INTO certs (id, name) VALUES (20, 'ingress.example.com')`,
		`INSERT INTO ingresses (id, name, owner, labels, spec, generation, status, site_path, namespace_id)
			VALUES (1, 'web', 'test', '{}',
				'{"hosts":["web.example.com"],"backends":[],"routes":[],"tls":{"mode":"cert","cert_id":20,"dns_credential_id":9,"acme_user_id":4},"policy":{}}',
				1, '{"phase":"Ready","cert_id":20}', '', 0)`,
		`INSERT INTO ingresses (id, name, owner, labels, spec, generation, status, site_path, namespace_id)
			VALUES (2, 'plain', 'test', '{}',
				'{"hosts":[],"backends":[],"routes":[],"tls":{"mode":"none","cert_id":0},"policy":{}}',
				1, '{"phase":"Ready","cert_id":0}', '', 0)`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	assert.Equal(t, 2, importTestTableResult(t, result, "ingresses").Inserted)

	certID := importTestReadInt(t, controller, `SELECT id FROM certs WHERE name = ?`, "ingress.example.com")
	dnsID := importTestReadInt(t, controller, `SELECT id FROM dns_credentials WHERE name = ?`, "DNS")
	acmeID := importTestReadInt(t, controller, `SELECT id FROM acme_users WHERE email = ?`, "ops@example.com")
	require.NotZero(t, certID)
	require.NotZero(t, dnsID)
	require.NotZero(t, acmeID)

	spec := importTestReadString(t, controller, `SELECT spec FROM ingresses WHERE name = ?`, "web")
	var specValue map[string]any
	require.NoError(t, json.Unmarshal([]byte(spec), &specValue))
	tls := specValue["tls"].(map[string]any)
	assert.Equal(t, float64(certID), tls["cert_id"])
	assert.Equal(t, float64(dnsID), tls["dns_credential_id"])
	assert.Equal(t, float64(acmeID), tls["acme_user_id"])

	status := importTestReadString(t, controller, `SELECT status FROM ingresses WHERE name = ?`, "web")
	var statusValue map[string]any
	require.NoError(t, json.Unmarshal([]byte(status), &statusValue))
	assert.Equal(t, float64(certID), statusValue["cert_id"])

	plainSpec := importTestReadString(t, controller, `SELECT spec FROM ingresses WHERE name = ?`, "plain")
	var plainValue map[string]any
	require.NoError(t, json.Unmarshal([]byte(plainSpec), &plainValue))
	assert.Equal(t, float64(0), plainValue["tls"].(map[string]any)["cert_id"], "zero stays zero")
}

func TestImportFailsUnresolvableIngressJSONReference(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`CREATE TABLE ingresses (id INTEGER PRIMARY KEY, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME, name TEXT, owner TEXT, external_id TEXT, labels TEXT, spec TEXT, generation INTEGER, status TEXT, site_path TEXT, namespace_id INTEGER)`,
		`INSERT INTO ingresses (id, name, owner, labels, spec, generation, status, site_path, namespace_id)
			VALUES (1, 'broken', 'test', '{}',
				'{"hosts":[],"backends":[],"routes":[],"tls":{"mode":"cert","cert_id":99},"policy":{}}',
				1, '{}', '', 0)`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	ingresses := importTestTableResult(t, result, "ingresses")
	assert.Equal(t, 0, ingresses.Inserted)
	assert.Equal(t, 1, ingresses.Failed)
	require.Len(t, ingresses.Notes, 1)
	assert.Contains(t, ingresses.Notes[0], "references missing certs id 99")
	assert.Equal(t, int64(0), importTestCount(t, controller, "ingresses"), "a row with a foreign id must not be stored")
}

func TestImportRemapsSiteConfigExternalNotifyIDs(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO external_notifies (id, type, description, language, config, levels, enabled)
			VALUES (7, 'webhook', 'ops', 'en', '{}', '[]', 1)`,
		`INSERT INTO external_notifies (id, type, description, language, config, levels, enabled)
			VALUES (8, 'dingtalk', 'dev', 'en', '{}', '[]', 1)`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, health_check_alert)
			VALUES (1, 'alert.example.com', 'alert.example.com', NULL, 0, 'alert.example.com:80', 80, 'http',
				'{"enabled":true,"failure_threshold":3,"external_notify_ids":[7,8,99]}')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 1, siteConfigs.Inserted)
	assert.Equal(t, 0, siteConfigs.Failed)
	assert.Contains(t, strings.Join(siteConfigs.Notes, " "), "dropped 1 unresolvable id(s)")

	opsID := importTestReadInt(t, controller, `SELECT id FROM external_notifies WHERE description = ?`, "ops")
	devID := importTestReadInt(t, controller, `SELECT id FROM external_notifies WHERE description = ?`, "dev")
	require.NotZero(t, opsID)
	require.NotZero(t, devID)

	alert := importTestReadString(t, controller,
		`SELECT health_check_alert FROM site_configs WHERE site_key = ?`, "alert.example.com")
	var alertValue map[string]any
	require.NoError(t, json.Unmarshal([]byte(alert), &alertValue))
	ids := alertValue["external_notify_ids"].([]any)
	require.Len(t, ids, 2)
	assert.Equal(t, float64(opsID), ids[0])
	assert.Equal(t, float64(devID), ids[1])
	assert.Equal(t, true, alertValue["enabled"])
	assert.Equal(t, float64(3), alertValue["failure_threshold"])
}

func TestImportDropsAllSiteConfigExternalNotifyIDsWhenNoChannelWasImported(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// external_notifies has no row for the referenced id.
	importTestExec(t, source,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, health_check_alert)
			VALUES (1, 'orphan-alert.example.com', 'orphan-alert.example.com', NULL, 0, 'orphan-alert.example.com:80', 80, 'http',
				'{"enabled":true,"external_notify_ids":[42]}')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 1, siteConfigs.Inserted)
	assert.Equal(t, 0, siteConfigs.Failed)
	assert.Contains(t, strings.Join(siteConfigs.Notes, " "), "dropped 1 unresolvable id(s)")

	alert := importTestReadString(t, controller,
		`SELECT health_check_alert FROM site_configs WHERE site_key = ?`, "orphan-alert.example.com")
	var alertValue map[string]any
	require.NoError(t, json.Unmarshal([]byte(alert), &alertValue))
	assert.Empty(t, alertValue["external_notify_ids"], "an unresolvable channel id must be dropped")
}

func TestImportFailsInvalidSiteConfigHealthCheckAlertJSON(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, health_check_alert)
			VALUES (1, 'invalid-alert.example.com', 'invalid-alert.example.com', NULL, 0, 'invalid-alert.example.com:80', 80, 'http',
				'not-json{')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 0, siteConfigs.Inserted)
	assert.Equal(t, 1, siteConfigs.Failed)
	require.Len(t, siteConfigs.Notes, 1)
	assert.Contains(t, siteConfigs.Notes[0], "not valid JSON")
	assert.Equal(t, int64(0), importTestCount(t, controller, "site_configs"))
}

const importTestNamespacesTable = `CREATE TABLE namespaces (
	id INTEGER PRIMARY KEY,
	created_at DATETIME,
	updated_at DATETIME,
	deleted_at DATETIME,
	name TEXT,
	legacy_member_names TEXT,
	replica_source TEXT,
	sync_node_ids TEXT,
	order_id INTEGER,
	post_sync_action TEXT,
	upstream_test_type TEXT,
	deploy_mode TEXT,
	sync_strategy TEXT,
	sync_interval_minutes INTEGER
)`

func TestImportClearsNamespaceLegacyMemberNames(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		importTestNamespacesTable,
		`INSERT INTO namespaces (id, name, legacy_member_names, sync_node_ids)
			VALUES (1, 'imported', '{"1":"old-name","2":"older-name"}', '[1,2]')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	namespaces := importTestTableResult(t, result, "namespaces")
	assert.Equal(t, 1, namespaces.Inserted)
	assert.Equal(t, 0, namespaces.Failed)
	assert.Contains(t, strings.Join(namespaces.Notes, " "), "legacy_member_names cleared (2 source node id(s))")

	assert.Equal(t, "{}", importTestReadString(t, controller,
		`SELECT legacy_member_names FROM namespaces WHERE name = ?`, "imported"))
	assert.Equal(t, "[]", importTestReadString(t, controller,
		`SELECT sync_node_ids FROM namespaces WHERE name = ?`, "imported"))
}

func TestImportLeavesEmptyNamespaceLegacyMemberNamesAlone(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		importTestNamespacesTable,
		`INSERT INTO namespaces (id, name, legacy_member_names, sync_node_ids) VALUES (1, 'empty', '{}', '[]')`,
		`INSERT INTO namespaces (id, name, legacy_member_names, sync_node_ids) VALUES (2, 'null', NULL, '[]')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	namespaces := importTestTableResult(t, result, "namespaces")
	assert.Equal(t, 2, namespaces.Inserted)
	assert.Equal(t, 0, namespaces.Failed)
	for _, note := range namespaces.Notes {
		assert.NotContains(t, note, "legacy_member_names")
	}
	assert.Equal(t, "{}", importTestReadString(t, controller,
		`SELECT legacy_member_names FROM namespaces WHERE name = ?`, "empty"))
	var nullValue sql.NullString
	require.NoError(t, controller.Raw(
		`SELECT legacy_member_names FROM namespaces WHERE name = ?`, "null").Row().Scan(&nullValue))
	assert.False(t, nullValue.Valid, "a null legacy_member_names must stay null")
}

func TestImportClearsNamespaceReplicaSource(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	// The controller already marks a namespace as a replica of the same source
	// instance; the imported plain namespace must not collide with it.
	importTestControllerExec(t, controller,
		`INSERT INTO namespaces (name, replica_source) VALUES (?, ?)`,
		"controller-replica", "shared-source")
	importTestExec(t, source,
		importTestNamespacesTable,
		`INSERT INTO namespaces (id, name, legacy_member_names, replica_source, sync_node_ids)
			VALUES (1, 'imported', '{}', 'shared-source', '[]')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	namespaces := importTestTableResult(t, result, "namespaces")
	assert.Equal(t, 1, namespaces.Inserted)
	assert.Equal(t, 0, namespaces.Failed)
	assert.Contains(t, strings.Join(namespaces.Notes, " "), "replica_source cleared (shared-source)")

	var replicaSource sql.NullString
	require.NoError(t, controller.Raw(
		`SELECT replica_source FROM namespaces WHERE name = ?`, "imported").Row().Scan(&replicaSource))
	assert.False(t, replicaSource.Valid, "an imported namespace must be a plain local namespace")
	assert.Equal(t, int64(1), importTestReadInt(t, controller,
		`SELECT COUNT(*) FROM namespaces WHERE replica_source = ?`, "shared-source"))
}

func TestImportClearsAdditionalEncryptedColumns(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`CREATE TABLE blocklist_sources (id INTEGER PRIMARY KEY, name TEXT, kind TEXT, config TEXT, refresh_seconds INTEGER, enabled NUMERIC)`,
		`INSERT INTO blocklist_sources (id, name, kind, config, enabled) VALUES (1, 'block', 'plugin:blocklist', '{"token":"block-secret"}', 1)`,
		`CREATE TABLE cert_deploy_targets (id INTEGER PRIMARY KEY, name TEXT, kind TEXT, config TEXT, cert_id INTEGER, enabled NUMERIC)`,
		`INSERT INTO cert_deploy_targets (id, name, kind, config, enabled) VALUES (1, 'target', 'plugin:deploy', '{"auth":"deploy-secret"}', 1)`,
		`CREATE TABLE upstream_discoveries (id INTEGER PRIMARY KEY, upstream_name TEXT, kind TEXT, service TEXT, config TEXT, refresh_seconds INTEGER, enabled NUMERIC)`,
		`INSERT INTO upstream_discoveries (id, upstream_name, kind, service, config, enabled) VALUES (1, 'upstream', 'plugin:discovery', 'service', '{"auth":"discovery-secret"}', 1)`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, probe_config)
			VALUES (1, 'probe.example.com', 'probe.example.com', NULL, 0, 'probe.example.com:80', 80, 'http', '{"token":"probe-secret"}')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)

	for _, tableColumn := range []string{
		"blocklist_sources.config",
		"cert_deploy_targets.config",
		"site_configs.probe_config",
		"upstream_discoveries.config",
	} {
		assert.Contains(t, result.ClearedColumns, tableColumn)
	}
	for _, statement := range []string{
		`SELECT COUNT(*) FROM blocklist_sources WHERE config IS NOT NULL`,
		`SELECT COUNT(*) FROM cert_deploy_targets WHERE config IS NOT NULL`,
		`SELECT COUNT(*) FROM site_configs WHERE probe_config IS NOT NULL`,
		`SELECT COUNT(*) FROM upstream_discoveries WHERE config IS NOT NULL`,
	} {
		assert.Equal(t, int64(0), importTestReadInt(t, controller, statement), statement)
	}
}

func TestImportClearsDelegatedCertificateMetadata(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO certs (id, name, delegated_node_id, delegated_config_name, remote_ssl_certificate_path, remote_ssl_certificate_key_path)
			VALUES (1, 'delegated.example.com', 5, 'remote.example.com.conf',
				'/etc/nginx/ssl/delegated/fullchain.cer', '/etc/nginx/ssl/delegated/private.key')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	for _, tableColumn := range []string{
		"certs.delegated_node_id",
		"certs.delegated_config_name",
		"certs.remote_ssl_certificate_path",
		"certs.remote_ssl_certificate_key_path",
	} {
		assert.Contains(t, result.ClearedColumns, tableColumn)
	}
	for _, statement := range []string{
		`SELECT COUNT(*) FROM certs WHERE delegated_node_id IS NOT NULL`,
		`SELECT COUNT(*) FROM certs WHERE delegated_config_name IS NOT NULL`,
		`SELECT COUNT(*) FROM certs WHERE remote_ssl_certificate_path IS NOT NULL`,
		`SELECT COUNT(*) FROM certs WHERE remote_ssl_certificate_key_path IS NOT NULL`,
	} {
		assert.Equal(t, int64(0), importTestReadInt(t, controller, statement), statement)
	}
}

func TestImportNotesHealthCheckClientCertificatePaths(t *testing.T) {
	controller := importTestControllerDatabase(t)
	sourcePath, source := importTestSourceDatabase(t)

	importTestExec(t, source,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, health_check_config)
			VALUES (1, 'mtls.example.com', 'mtls.example.com', NULL, 0, 'mtls.example.com:443', 443, 'https',
				'{"protocol":"https","client_cert":"/etc/nginx/ssl/mtls/client.pem","client_key":"/etc/nginx/ssl/mtls/client.key"}')`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, health_check_config)
			VALUES (2, 'plain.example.com', 'plain.example.com', NULL, 0, 'plain.example.com:80', 80, 'http',
				'{"protocol":"http","client_cert":"","client_key":""}')`,
		`INSERT INTO site_configs (id, site_key, site_name, site_id, site_index, host, port, scheme, health_check_config)
			VALUES (3, 'lenient.example.com', 'lenient.example.com', NULL, 0, 'lenient.example.com:80', 80, 'http',
				'not-json{')`)
	require.NoError(t, source.Close())

	result, err := Import(ImportOptions{DatabasePath: sourcePath})
	require.NoError(t, err)
	siteConfigs := importTestTableResult(t, result, "site_configs")
	assert.Equal(t, 3, siteConfigs.Inserted)
	assert.Equal(t, 0, siteConfigs.Failed)

	noteCount := 0
	for _, note := range siteConfigs.Notes {
		if strings.Contains(note, "health_check_config.client_cert/client_key reference files that were not imported") {
			noteCount++
		}
	}
	assert.Equal(t, 1, noteCount)
	assert.Equal(t, int64(3), importTestCount(t, controller, "site_configs"))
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
