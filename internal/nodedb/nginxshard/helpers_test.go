package nginxshard

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

// openTestDB opens a fresh node database with the nodedb base schema.
func openTestDB(t *testing.T) *nodedb.DB {
	t.Helper()
	db, err := nodedb.Open(context.Background(), nodedb.Config{
		Path:    filepath.Join(t.TempDir(), "node.db"),
		NodeKey: "1",
	})
	if err != nil {
		t.Fatalf("nodedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// migrateShard registers and applies the shard migrations.
func migrateShard(t *testing.T, db *nodedb.DB) {
	t.Helper()
	if err := Register(db); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
}

// newTestStore opens a database, applies the shard migrations and returns a
// store over it.
func newTestStore(t *testing.T) (*Store, *nodedb.DB) {
	t.Helper()
	db := openTestDB(t)
	migrateShard(t, db)
	return New(db), db
}

// mustUID returns a fresh external identity.
func mustUID(t *testing.T) string {
	t.Helper()
	uid, err := NewUID()
	if err != nil {
		t.Fatalf("NewUID: %v", err)
	}
	return uid
}

// testSite returns a minimal site for path.
func testSite(path string) Site {
	return Site{Path: path, SyncNodeIDs: []uint64{}}
}

// tableExists reports whether a table exists in the node database.
func tableExists(t *testing.T, db *nodedb.DB, table string) bool {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow(
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&count); err != nil {
		t.Fatalf("inspect table %s: %v", table, err)
	}
	return count == 1
}

// indexExists reports whether an index exists in the node database.
func indexExists(t *testing.T, db *nodedb.DB, index string) bool {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow(
		"SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?", index).Scan(&count); err != nil {
		t.Fatalf("inspect index %s: %v", index, err)
	}
	return count == 1
}

// columnExists reports whether a table has a column.
func columnExists(t *testing.T, db *nodedb.DB, table, column string) bool {
	t.Helper()
	rows, err := db.SQL().Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		t.Fatalf("inspect columns of %s: %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("inspect columns of %s: %v", table, err)
		}
		if name == column {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("inspect columns of %s: %v", table, err)
	}
	return false
}

// countRows counts the rows of a trusted shard table name.
func countRows(t *testing.T, db *nodedb.DB, table string) int {
	t.Helper()
	var count int
	if err := db.SQL().QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}
