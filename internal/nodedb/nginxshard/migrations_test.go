package nginxshard

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

func TestMigrationsFreshDatabase(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	version, err := db.Version(ctx, Module)
	if err != nil {
		t.Fatalf("Version before migrate: %v", err)
	}
	if version != 0 {
		t.Fatalf("version before migrate = %d, want 0", version)
	}
	report, err := func() (nodedb.MigrationReport, error) {
		if err := Register(db); err != nil {
			return nodedb.MigrationReport{}, err
		}
		return db.Migrate(ctx)
	}()
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(report.Applied) != len(Migrations) {
		t.Fatalf("applied = %d, want %d", len(report.Applied), len(Migrations))
	}
	if got := report.Versions[Module]; got != int64(len(Migrations)) {
		t.Fatalf("report version = %d, want %d", got, len(Migrations))
	}
	version, err = db.Version(ctx, Module)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if version != int64(len(Migrations)) {
		t.Fatalf("version = %d, want %d", version, len(Migrations))
	}
	for _, table := range []string{TableSites, TableStreams, TableAccessLists, TableUpstreamConfigs} {
		if !tableExists(t, db, table) {
			t.Errorf("table %s was not created", table)
		}
	}
	for _, index := range []string{
		"idx_sites_uid", "idx_sites_path", "idx_sites_namespace_uid",
		"idx_streams_uid", "idx_streams_path", "idx_streams_namespace_uid",
		"idx_access_lists_uid", "idx_access_lists_slug", "idx_access_lists_name",
		"idx_upstream_configs_uid", "idx_upstream_configs_socket", "idx_upstream_configs_enabled",
	} {
		if !indexExists(t, db, index) {
			t.Errorf("index %s was not created", index)
		}
	}
	for _, column := range []string{"id", "uid", "created_at", "updated_at", "version", "payload"} {
		if !columnExists(t, db, TableSites, column) {
			t.Errorf("sites is missing column %s", column)
		}
	}
	for _, column := range []string{"path", "namespace_uid", "managed_by", "sync_node_ids"} {
		if !columnExists(t, db, TableSites, column) {
			t.Errorf("sites is missing column %s", column)
		}
	}
	for _, column := range []string{"path", "namespace_uid", "sync_node_ids"} {
		if !columnExists(t, db, TableStreams, column) {
			t.Errorf("streams is missing column %s", column)
		}
	}
	for _, column := range []string{"name", "slug", "fallback"} {
		if !columnExists(t, db, TableAccessLists, column) {
			t.Errorf("access_lists is missing column %s", column)
		}
	}
	for _, column := range []string{"socket", "enabled"} {
		if !columnExists(t, db, TableUpstreamConfigs, column) {
			t.Errorf("upstream_configs is missing column %s", column)
		}
	}

	second, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if len(second.Applied) != 0 {
		t.Errorf("second Migrate applied %d migrations, want 0", len(second.Applied))
	}
}

// TestMigrationsOnExistingBaseSchema proves the shard applies on a node
// database that already carries the nodedb base schema and another module's
// migration.
func TestMigrationsOnExistingBaseSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: "7"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !tableExists(t, db, "nodedb_meta") || !tableExists(t, db, "nodedb_migrations") {
		t.Fatal("nodedb base schema is missing after Open")
	}
	base := nodedb.Migration{
		Module: "cert-store", Version: 1, Name: "create_certs",
		SQL: []string{"CREATE TABLE certs (id INTEGER PRIMARY KEY, fingerprint TEXT NOT NULL)"},
	}
	if err := nodedb.RegisterMigrations(db, base); err != nil {
		t.Fatalf("register base migration: %v", err)
	}
	baseReport, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate base: %v", err)
	}
	if len(baseReport.Applied) != 1 {
		t.Fatalf("base applied = %d, want 1", len(baseReport.Applied))
	}

	migrateShard(t, db)
	if got, err := db.Version(ctx, Module); err != nil || got != int64(len(Migrations)) {
		t.Fatalf("shard version = %d, %v; want %d", got, err, len(Migrations))
	}
	if got, err := db.Version(ctx, "cert-store"); err != nil || got != 1 {
		t.Fatalf("base module version = %d, %v; want 1", got, err)
	}
	if !tableExists(t, db, "certs") {
		t.Fatal("the pre-existing cert-store table was lost")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen the database: the ledger must keep both modules up to date.
	reopened, err := nodedb.Open(ctx, nodedb.Config{Path: path, NodeKey: "7"})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if err := Register(reopened); err != nil {
		t.Fatalf("register on reopened database: %v", err)
	}
	report, err := reopened.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate reopened database: %v", err)
	}
	if len(report.Applied) != 0 {
		t.Errorf("reopened database applied %d migrations, want 0", len(report.Applied))
	}
	applied, err := reopened.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	modules := make(map[string]int64)
	for _, row := range applied {
		modules[row.Module] = row.Version
	}
	if modules[Module] != int64(len(Migrations)) || modules["cert-store"] != 1 {
		t.Errorf("ledger modules = %v", modules)
	}
}
func TestMigratedTablesEnforceUniqueKeysAtTheDatabase(t *testing.T) {
	db := openTestDB(t)
	migrateShard(t, db)
	store := New(db)
	created, err := store.CreateSite(context.Background(), Site{Path: "/unique"})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	now := formatTime(time.Now())
	if _, err := db.SQL().Exec(
		"INSERT INTO sites (uid, path, created_at, updated_at) VALUES (?, ?, ?, ?)",
		created.UID, "/duplicate-uid", now, now); err == nil {
		t.Fatal("raw insert with a duplicate uid succeeded")
	}
	if _, err := db.SQL().Exec(
		"INSERT INTO sites (uid, path, created_at, updated_at) VALUES (?, ?, ?, ?)",
		mustUID(t), "/unique", now, now); err == nil {
		t.Fatal("raw insert with a duplicate path succeeded")
	}
}
