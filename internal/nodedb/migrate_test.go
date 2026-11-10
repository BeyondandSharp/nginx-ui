package nodedb

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestRegisterMigrationsValidation(t *testing.T) {
	cases := []struct {
		name       string
		migrations []Migration
		want       error
	}{
		{"empty module", []Migration{{Module: "", Version: 1, Name: "x", SQL: []string{"SELECT 1"}}}, nil},
		{"zero version", []Migration{{Module: "m", Version: 0, Name: "x", SQL: []string{"SELECT 1"}}}, nil},
		{"empty name", []Migration{{Module: "m", Version: 1, Name: "", SQL: []string{"SELECT 1"}}}, nil},
		{"no statements", []Migration{{Module: "m", Version: 1, Name: "x"}}, nil},
		{"blank statement", []Migration{{Module: "m", Version: 1, Name: "x", SQL: []string{"  "}}}, nil},
		{"duplicate version", []Migration{
			{Module: "m", Version: 1, Name: "a", SQL: []string{"SELECT 1"}},
			{Module: "m", Version: 1, Name: "b", SQL: []string{"SELECT 2"}},
		}, ErrMigrationOrder},
		{"non-monotonic", []Migration{
			{Module: "m", Version: 2, Name: "a", SQL: []string{"SELECT 2"}},
			{Module: "m", Version: 1, Name: "b", SQL: []string{"SELECT 1"}},
		}, ErrMigrationOrder},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			db := openTestDB(t, "node-a")
			err := RegisterMigrations(db, testCase.migrations...)
			if err == nil {
				t.Fatalf("RegisterMigrations succeeded, want error")
			}
			if testCase.want != nil && !errors.Is(err, testCase.want) {
				t.Fatalf("error = %v, want %v", err, testCase.want)
			}
		})
	}

	db := openTestDB(t, "node-a")
	first := Migration{Module: "m", Version: 1, Name: "one", SQL: []string{"SELECT 1"}}
	third := Migration{Module: "m", Version: 3, Name: "three", SQL: []string{"SELECT 3"}}
	second := Migration{Module: "m", Version: 2, Name: "two", SQL: []string{"SELECT 2"}}
	if err := RegisterMigrations(db, first); err != nil {
		t.Fatalf("register version 1: %v", err)
	}
	if err := RegisterMigrations(db, first); !errors.Is(err, ErrMigrationOrder) {
		t.Fatalf("duplicate across calls error = %v, want ErrMigrationOrder", err)
	}
	if err := RegisterMigrations(db, third); err != nil {
		t.Fatalf("register version 3: %v", err)
	}
	if err := RegisterMigrations(db, second); !errors.Is(err, ErrMigrationOrder) {
		t.Fatalf("out-of-order across calls error = %v, want ErrMigrationOrder", err)
	}
	other := Migration{Module: "other", Version: 1, Name: "one", SQL: []string{"SELECT 1"}}
	if err := RegisterMigrations(db, other); err != nil {
		t.Fatalf("register other module: %v", err)
	}
}

func TestMigrateAppliesAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, "node-a", func(cfg *Config) { cfg.Now = fixedNow })
	report := migrateAll(t, db, testMigrations()...)
	if len(report.Applied) != 3 {
		t.Fatalf("applied = %d, want 3", len(report.Applied))
	}
	wantVersions := map[string]int64{"items": 2, "certs": 1}
	for module, want := range wantVersions {
		if got := report.Versions[module]; got != want {
			t.Errorf("report.Versions[%q] = %d, want %d", module, got, want)
		}
		if got, err := db.Version(ctx, module); err != nil || got != want {
			t.Errorf("Version(%q) = %d, %v; want %d, nil", module, got, err, want)
		}
	}
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	if len(applied) != 3 {
		t.Fatalf("ledger rows = %d, want 3", len(applied))
	}
	wantOrder := []struct {
		module  string
		version int64
	}{
		{"certs", 1},
		{"items", 1},
		{"items", 2},
	}
	for index, want := range wantOrder {
		if applied[index].Module != want.module || applied[index].Version != want.version {
			t.Errorf("ledger[%d] = %s v%d, want %s v%d", index, applied[index].Module, applied[index].Version, want.module, want.version)
		}
		if applied[index].Checksum == "" {
			t.Errorf("ledger[%d] has empty checksum", index)
		}
		if !applied[index].AppliedAt.Equal(fixedNow()) {
			t.Errorf("ledger[%d] applied_at = %v, want %v", index, applied[index].AppliedAt, fixedNow())
		}
	}

	second, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if len(second.Applied) != 0 {
		t.Errorf("second Migrate applied %d migrations, want 0", len(second.Applied))
	}
	if second.Versions["items"] != 2 || second.Versions["certs"] != 1 {
		t.Errorf("second report versions = %v", second.Versions)
	}
	if err := db.Tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "works")
		return err
	}); err != nil {
		t.Fatalf("use migrated table: %v", err)
	}
}

func TestMigrateChecksumDriftChangesNothing(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/node.db"
	first, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	migrateAll(t, first, testMigrations()...)
	original, err := first.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	second, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close()
	migrations := testMigrations()
	drifted := migrations[0]
	drifted.SQL = []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, renamed TEXT NOT NULL)"}
	extra := Migration{Module: "items", Version: 3, Name: "should_not_apply", SQL: []string{"CREATE TABLE drift_extra (x INTEGER)"}}
	if err := RegisterMigrations(second, drifted, migrations[1], extra); err != nil {
		t.Fatalf("register drifted migrations: %v", err)
	}
	if _, err := second.Migrate(ctx); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Migrate error = %v, want ErrChecksumMismatch", err)
	}
	if version, err := second.Version(ctx, "items"); err != nil || version != 2 {
		t.Errorf("items version after drift = %d, %v; want 2, nil", version, err)
	}
	var extraTables int
	if err := second.SQL().QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'drift_extra'").Scan(&extraTables); err != nil {
		t.Fatalf("check extra table: %v", err)
	}
	if extraTables != 0 {
		t.Error("migration after drift was applied")
	}
	current, err := second.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	for index := range original {
		if current[index].Checksum != original[index].Checksum {
			t.Errorf("ledger checksum changed for %s v%d", original[index].Module, original[index].Version)
		}
	}
}

func TestMigrateSchemaNewer(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/node.db"
	first, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	migrateAll(t, first, testMigrations()...)
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	second, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close()
	// Register only the first items migration; version 2 exists in the database.
	older := testMigrations()[:1]
	if err := RegisterMigrations(second, older...); err != nil {
		t.Fatalf("register older schema: %v", err)
	}
	if _, err := second.Migrate(ctx); !errors.Is(err, ErrSchemaNewer) {
		t.Fatalf("Migrate error = %v, want ErrSchemaNewer", err)
	}
	if version, err := second.Version(ctx, "items"); err != nil || version != 2 {
		t.Errorf("items version = %d, %v; want 2, nil", version, err)
	}
}

func TestMigrateConcurrentHandles(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/node.db"
	migrations := testMigrations()
	open := func() *DB {
		db, err := Open(ctx, Config{Path: path, NodeKey: "node-a", BusyTimeout: 10 * time.Second})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := RegisterMigrations(db, migrations...); err != nil {
			t.Fatalf("RegisterMigrations: %v", err)
		}
		return db
	}
	first := open()
	second := open()

	reports := make([]MigrationReport, 2)
	errs := make([]error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		reports[0], errs[0] = first.Migrate(ctx)
	}()
	go func() {
		defer wait.Done()
		reports[1], errs[1] = second.Migrate(ctx)
	}()
	wait.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Migrate %d: %v", index, err)
		}
	}
	total := len(reports[0].Applied) + len(reports[1].Applied)
	if total != len(migrations) {
		t.Errorf("migrations reported applied = %d, want %d", total, len(migrations))
	}
	applied, err := first.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	if len(applied) != len(migrations) {
		t.Errorf("ledger rows = %d, want %d", len(applied), len(migrations))
	}
	if version, err := first.Version(ctx, "items"); err != nil || version != 2 {
		t.Errorf("items version = %d, %v; want 2, nil", version, err)
	}
	if version, err := second.Version(ctx, "certs"); err != nil || version != 1 {
		t.Errorf("certs version = %d, %v; want 1, nil", version, err)
	}
}
