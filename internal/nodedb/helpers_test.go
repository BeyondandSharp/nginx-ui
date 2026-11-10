package nodedb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// openTestDB opens a database in a fresh temporary directory and registers a
// cleanup that closes it.
func openTestDB(t *testing.T, nodeKey string, tune ...func(*Config)) *DB {
	t.Helper()
	cfg := Config{Path: filepath.Join(t.TempDir(), "node.db"), NodeKey: nodeKey}
	for _, apply := range tune {
		apply(&cfg)
	}
	db, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// openTestDBAt opens a database at an explicit path.
func openTestDBAt(t *testing.T, path, nodeKey string, tune ...func(*Config)) *DB {
	t.Helper()
	cfg := Config{Path: path, NodeKey: nodeKey}
	for _, apply := range tune {
		apply(&cfg)
	}
	db, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// testMigrations returns migrations for two module namespaces.
func testMigrations() []Migration {
	return []Migration{
		{Module: "items", Version: 1, Name: "create_items", SQL: []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL)"}},
		{Module: "items", Version: 2, Name: "index_items_name", SQL: []string{"CREATE INDEX idx_items_name ON items (name)"}},
		{Module: "certs", Version: 1, Name: "create_certs", SQL: []string{"CREATE TABLE certs (id INTEGER PRIMARY KEY, fingerprint TEXT NOT NULL)"}},
	}
}

// migrateAll registers and applies migrations, failing the test on error.
func migrateAll(t *testing.T, db *DB, migrations ...Migration) MigrationReport {
	t.Helper()
	if err := RegisterMigrations(db, migrations...); err != nil {
		t.Fatalf("RegisterMigrations: %v", err)
	}
	report, err := db.Migrate(context.Background())
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return report
}

// newSealerKey returns a random 32-byte AES key.
func newSealerKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return key
}

// countRows counts the rows of a table with a trusted name.
func countRows(t *testing.T, db *DB, table string) int {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

// pathMode returns the permission bits of a path.
func pathMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

// openRawSQLite opens a plain SQLite connection for fixtures.
func openRawSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return raw
}

// fixedNow is a deterministic clock for ledger and manifest assertions.
func fixedNow() time.Time {
	return time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
}
