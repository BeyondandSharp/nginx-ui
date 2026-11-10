package nodedb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenFreshAndReopen(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "node-db", "node-a", "node.db")
	cfg := Config{Path: path, NodeKey: "node-a", Now: fixedNow}
	db, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got, want := db.Path(), path; got != want {
		t.Errorf("Path() = %q, want %q", got, want)
	}
	if got, want := db.NodeKey(), "node-a"; got != want {
		t.Errorf("NodeKey() = %q, want %q", got, want)
	}
	readMeta := func(key string) string {
		t.Helper()
		var value string
		if err := db.SQL().QueryRow("SELECT value FROM nodedb_meta WHERE key = ?", key).Scan(&value); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		return value
	}
	if got, want := readMeta("node_key"), "node-a"; got != want {
		t.Errorf("stored node_key = %q, want %q", got, want)
	}
	if got, want := readMeta("format_version"), FormatVersion; got != want {
		t.Errorf("stored format_version = %q, want %q", got, want)
	}
	pragmas := []struct {
		name string
		want string
	}{
		{"journal_mode", "wal"},
		{"synchronous", "1"},
		{"foreign_keys", "1"},
		{"busy_timeout", "5000"},
	}
	for _, pragma := range pragmas {
		var got string
		if err := db.SQL().QueryRow("PRAGMA " + pragma.name).Scan(&got); err != nil {
			t.Fatalf("pragma %s: %v", pragma.name, err)
		}
		if got != pragma.want {
			t.Errorf("pragma %s = %q, want %q", pragma.name, got, pragma.want)
		}
	}
	if mode := pathMode(t, path); mode != 0o600 {
		t.Errorf("database file mode = %o, want 600", mode)
	}
	if mode := pathMode(t, filepath.Dir(path)); mode != 0o700 {
		t.Errorf("node key directory mode = %o, want 700", mode)
	}
	if mode := pathMode(t, filepath.Dir(filepath.Dir(path))); mode != 0o700 {
		t.Errorf("node-db directory mode = %o, want 700", mode)
	}
	if err := db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error { return nil }); err != nil {
		t.Fatalf("empty Tx: %v", err)
	}
	if _, err := db.SQL().Exec("CREATE TABLE persisted (id INTEGER PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
		t.Fatalf("create persisted: %v", err)
	}
	if _, err := db.SQL().Exec("INSERT INTO persisted (value) VALUES (?)", "kept"); err != nil {
		t.Fatalf("insert persisted: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if version, err := reopened.Version(ctx, "items"); err != nil || version != 0 {
		t.Fatalf("Version = %d, %v; want 0, nil", version, err)
	}
	var value string
	if err := reopened.SQL().QueryRow("SELECT value FROM persisted WHERE id = 1").Scan(&value); err != nil {
		t.Fatalf("read after reopen: %v", err)
	}
	if value != "kept" {
		t.Errorf("value after reopen = %q, want kept", value)
	}
}

func TestOpenCustomBusyTimeout(t *testing.T) {
	db := openTestDB(t, "node-a", func(cfg *Config) { cfg.BusyTimeout = 250 * time.Millisecond })
	var timeout string
	if err := db.SQL().QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil {
		t.Fatalf("pragma busy_timeout: %v", err)
	}
	if timeout != "250" {
		t.Errorf("busy_timeout = %q, want 250", timeout)
	}
}

func TestOpenNodeKeyMismatchChangesNothing(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "node.db")
	db, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	migrateAll(t, db, testMigrations()...)
	if err := db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "kept")
		return err
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, before, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash before: %v", err)
	}

	if _, err := Open(ctx, Config{Path: path, NodeKey: "node-b"}); err == nil || !errors.Is(err, ErrNodeKeyMismatch) {
		t.Fatalf("Open with mismatched key error = %v, want ErrNodeKeyMismatch", err)
	}
	_, after, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash after: %v", err)
	}
	if after != before {
		t.Errorf("database file changed on node key mismatch")
	}

	reopened, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("reopen with original key: %v", err)
	}
	defer reopened.Close()
	if count := countRows(t, reopened, "items"); count != 1 {
		t.Errorf("items rows = %d, want 1", count)
	}
}

func TestOpenInvalidDatabaseChangesNothing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "foreign.db")
	raw := openRawSQLite(t, path)
	if _, err := raw.Exec("CREATE TABLE foreign_table (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("create foreign table: %v", err)
	}
	var journalBefore string
	if err := raw.QueryRow("PRAGMA journal_mode").Scan(&journalBefore); err != nil {
		t.Fatalf("journal_mode before: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}
	_, before, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash before: %v", err)
	}
	if _, err := Open(ctx, Config{Path: path, NodeKey: "node-a"}); err == nil || !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("Open foreign database error = %v, want ErrInvalidDatabase", err)
	}
	_, after, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash after: %v", err)
	}
	if after != before {
		t.Errorf("foreign database changed during rejected Open")
	}
	raw = openRawSQLite(t, path)
	var journalAfter string
	if err := raw.QueryRow("PRAGMA journal_mode").Scan(&journalAfter); err != nil {
		t.Fatalf("journal_mode after: %v", err)
	}
	if journalAfter != journalBefore {
		t.Errorf("journal_mode changed from %q to %q", journalBefore, journalAfter)
	}
}

func TestOpenReadOnly(t *testing.T) {
	ctx := context.Background()
	cfg := Config{Path: filepath.Join(t.TempDir(), "node.db"), NodeKey: "node-a"}
	db, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	migrateAll(t, db, testMigrations()...)
	if _, err := db.SQL().Exec("INSERT INTO items (name) VALUES (?)", "kept"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	cfg.ReadOnly = true
	readOnly, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("Open read-only: %v", err)
	}
	defer readOnly.Close()
	if err := readOnly.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error { return nil }); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Tx on read-only error = %v, want ErrReadOnly", err)
	}
	if _, err := readOnly.SQL().Exec("INSERT INTO items (name) VALUES (?)", "nope"); err == nil {
		t.Fatal("read-only SQL write succeeded, want error")
	}
	if _, err := readOnly.SQL().Exec("CREATE TABLE nope (x INTEGER)"); err == nil {
		t.Fatal("read-only DDL succeeded, want error")
	}
	var count int
	if err := readOnly.ReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM items").Scan(&count)
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	if count != 1 {
		t.Errorf("read-only count = %d, want 1", count)
	}
	if version, err := readOnly.Version(ctx, "items"); err != nil || version != 2 {
		t.Errorf("read-only Version = %d, %v; want 2, nil", version, err)
	}
	if err := readOnly.IntegrityCheck(ctx); err != nil {
		t.Errorf("IntegrityCheck: %v", err)
	}
	if report, err := readOnly.Migrate(ctx); !errors.Is(err, ErrReadOnly) {
		t.Errorf("Migrate on read-only error = %v, want ErrReadOnly", err)
	} else if len(report.Applied) != 0 {
		t.Errorf("Migrate on read-only applied %d migrations", len(report.Applied))
	}

	if _, err := Open(ctx, Config{Path: filepath.Join(t.TempDir(), "missing.db"), NodeKey: "node-a", ReadOnly: true}); err == nil {
		t.Fatal("read-only open of a missing file succeeded")
	}
	empty := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatalf("create empty file: %v", err)
	}
	if _, err := Open(ctx, Config{Path: empty, NodeKey: "node-a", ReadOnly: true}); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("read-only open of empty file error = %v, want ErrNotInitialized", err)
	}
	if _, err := Open(ctx, Config{Path: empty, NodeKey: "node-a"}); err != nil {
		t.Fatalf("read-write open of empty file: %v", err)
	}
}
