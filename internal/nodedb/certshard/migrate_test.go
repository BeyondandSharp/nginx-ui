package certshard

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

func TestMigrationsOnFreshDatabase(t *testing.T) {
	ctx := context.Background()
	db := openBareDB(t)
	if err := Register(db); err != nil {
		t.Fatalf("Register: %v", err)
	}
	report, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(report.Applied) != len(Migrations) {
		t.Fatalf("applied migrations = %d, want %d", len(report.Applied), len(Migrations))
	}
	if report.Versions[Module] != SchemaVersion {
		t.Errorf("report version = %d, want %d", report.Versions[Module], SchemaVersion)
	}
	version, err := db.Version(ctx, Module)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if version != SchemaVersion {
		t.Errorf("ledger version = %d, want %d", version, SchemaVersion)
	}

	assertTableExists(t, db, "certificates")
	assertTableExists(t, db, "cert_files")

	columns := tableColumns(t, db, "certificates")
	for _, want := range []string{
		"id", "uid", "name", "filename", "ssl_certificate_path",
		"ssl_certificate_key_path", "fingerprint", "domains", "auto_cert",
		"challenge_method", "profile", "key_type", "issue_node_id",
		"sync_node_ids", "status", "last_error", "last_attempt_at", "created_at",
		"updated_at", "version", "payload", "sealed_material",
	} {
		if !columns[want] {
			t.Errorf("certificates is missing column %q", want)
		}
	}
	fileColumns := tableColumns(t, db, "cert_files")
	for _, want := range []string{"cert_uid", "kind", "path", "sha256", "size", "updated_at"} {
		if !fileColumns[want] {
			t.Errorf("cert_files is missing column %q", want)
		}
	}

	indexes := tableIndexes(t, db, "certificates")
	for _, want := range []string{
		"idx_certificates_name", "idx_certificates_status", "idx_certificates_filename",
		"idx_certificates_issue_node_id", "idx_certificates_fingerprint",
	} {
		if !indexes[want] {
			t.Errorf("certificates is missing index %q", want)
		}
	}

	foreignKeys := tableForeignKeys(t, db, "cert_files")
	if len(foreignKeys) != 1 {
		t.Fatalf("cert_files foreign keys = %d, want 1", len(foreignKeys))
	}
	foreignKey := foreignKeys[0]
	if foreignKey.table != "certificates" || foreignKey.from != "cert_uid" ||
		foreignKey.to != "uid" || foreignKey.onDelete != "CASCADE" {
		t.Errorf("unexpected cert_files foreign key: %+v", foreignKey)
	}

	second, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if len(second.Applied) != 0 {
		t.Errorf("second Migrate applied %d migrations, want 0", len(second.Applied))
	}
}

func TestRegisterRejectsDuplicateVersions(t *testing.T) {
	db := openBareDB(t)
	if err := Register(db); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if err := Register(db); !errors.Is(err, nodedb.ErrMigrationOrder) {
		t.Fatalf("second Register error = %v, want ErrMigrationOrder", err)
	}
}

func TestRegisterNilDatabase(t *testing.T) {
	if err := Register(nil); err == nil {
		t.Fatal("Register(nil) succeeded, want error")
	}
}

func TestShardUpgradesExistingNodeDatabase(t *testing.T) {
	ctx := context.Background()
	db := openBareDB(t)
	// Another module already owns a migration namespace on this database.
	other := nodedb.Migration{
		Module: "other-module", Version: 1, Name: "create_other",
		SQL: []string{"CREATE TABLE other_records (id INTEGER PRIMARY KEY)"},
	}
	if err := nodedb.RegisterMigrations(db, other); err != nil {
		t.Fatalf("register other migration: %v", err)
	}
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate other module: %v", err)
	}
	if err := Register(db); err != nil {
		t.Fatalf("register shard: %v", err)
	}
	report, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate shard: %v", err)
	}
	if len(report.Applied) != len(Migrations) {
		t.Errorf("applied = %d, want %d", len(report.Applied), len(Migrations))
	}
	if report.Versions["other-module"] != 1 || report.Versions[Module] != SchemaVersion {
		t.Errorf("versions = %+v", report.Versions)
	}
	assertTableExists(t, db, "certificates")
}

// assertTableExists fails when the table is missing.
func assertTableExists(t *testing.T, db *nodedb.DB, table string) {
	t.Helper()
	var name string
	err := db.SQL().QueryRow("SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("table %q does not exist", table)
	}
	if err != nil {
		t.Fatalf("inspect table %q: %v", table, err)
	}
}

// tableColumns returns the column names of a table. The table name is a test
// constant, never user input.
func tableColumns(t *testing.T, db *nodedb.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.SQL().Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var (
			position     int
			name         string
			columnType   string
			notNull      int
			defaultValue sql.NullString
			primaryKey   int
		)
		if err := rows.Scan(&position, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			t.Fatalf("table_info(%s): %v", table, err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	return columns
}

// tableIndexes returns the explicit index names of a table.
func tableIndexes(t *testing.T, db *nodedb.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.SQL().Query("PRAGMA index_list(" + table + ")")
	if err != nil {
		t.Fatalf("index_list(%s): %v", table, err)
	}
	defer rows.Close()
	indexes := make(map[string]bool)
	for rows.Next() {
		var (
			sequence int
			name     string
			unique   int
			origin   string
			partial  int
		)
		if err := rows.Scan(&sequence, &name, &unique, &origin, &partial); err != nil {
			t.Fatalf("index_list(%s): %v", table, err)
		}
		indexes[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("index_list(%s): %v", table, err)
	}
	return indexes
}

// foreignKey is one PRAGMA foreign_key_list row.
type foreignKey struct {
	table    string
	from     string
	to       string
	onUpdate string
	onDelete string
}

// tableForeignKeys returns the foreign keys of a table.
func tableForeignKeys(t *testing.T, db *nodedb.DB, table string) []foreignKey {
	t.Helper()
	rows, err := db.SQL().Query("PRAGMA foreign_key_list(" + table + ")")
	if err != nil {
		t.Fatalf("foreign_key_list(%s): %v", table, err)
	}
	defer rows.Close()
	out := make([]foreignKey, 0)
	for rows.Next() {
		var (
			id       int
			sequence int
			item     foreignKey
			match    string
		)
		if err := rows.Scan(&id, &sequence, &item.table, &item.from, &item.to, &item.onUpdate, &item.onDelete, &match); err != nil {
			t.Fatalf("foreign_key_list(%s): %v", table, err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("foreign_key_list(%s): %v", table, err)
	}
	return out
}
