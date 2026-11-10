package nodedb

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestTxCommitAndRollback(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, "node-a")
	migrateAll(t, db, testMigrations()...)

	if err := db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "committed"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("commit Tx: %v", err)
	}
	if count := countRows(t, db, "items"); count != 1 {
		t.Fatalf("items rows after commit = %d, want 1", count)
	}

	rollback := errors.New("rollback please")
	err := db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "rolled-back"); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback Tx error = %v, want %v", err, rollback)
	}
	if count := countRows(t, db, "items"); count != 1 {
		t.Errorf("items rows after rollback = %d, want 1", count)
	}
}

func TestReadTx(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, "node-a")
	migrateAll(t, db, testMigrations()...)
	if _, err := db.SQL().Exec("INSERT INTO items (name) VALUES (?)", "visible"); err != nil {
		t.Fatalf("insert: %v", err)
	}

	var count int
	if err := db.ReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM items").Scan(&count)
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	if count != 1 {
		t.Errorf("ReadTx count = %d, want 1", count)
	}

	// A read transaction must not see another connection's uncommitted write.
	if err := db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "hidden"); err != nil {
			return err
		}
		if err := db.ReadTx(ctx, func(ctx context.Context, readTx *sql.Tx) error {
			return readTx.QueryRowContext(ctx, "SELECT count(*) FROM items").Scan(&count)
		}); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("ReadTx saw %d rows during an uncommitted write, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatalf("Tx with nested ReadTx: %v", err)
	}
	if count := countRows(t, db, "items"); count != 2 {
		t.Errorf("items rows after commit = %d, want 2", count)
	}

	// ReadTx is query-only for read-write databases too.
	if err := db.ReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "nope")
		return err
	}); err == nil {
		t.Fatal("write inside ReadTx succeeded, want error")
	}

	sentinel := errors.New("read rollback")
	if err := db.ReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("ReadTx error = %v, want %v", err, sentinel)
	}
}
