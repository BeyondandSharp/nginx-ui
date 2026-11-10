package nodedbshards

import (
	"context"
	"path/filepath"
	"sort"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

// TestModulesSorted guards the contract used by the lifecycle CLI and the node
// action binary: every shard is reported once, sorted by module namespace.
func TestModulesSorted(t *testing.T) {
	modules := Modules()
	if len(modules) == 0 {
		t.Fatal("no shard module is registered")
	}
	if !sort.StringsAreSorted(modules) {
		t.Fatalf("modules are not sorted: %v", modules)
	}
	seen := make(map[string]bool, len(modules))
	for _, module := range modules {
		if module == "" {
			t.Fatal("empty module name registered")
		}
		if seen[module] {
			t.Fatalf("module %q is registered twice", module)
		}
		seen[module] = true
	}
}

// TestMigrationsNonEmpty verifies that every registered shard ships at least one
// migration set and that no shard claims the same module namespace twice.
func TestMigrationsNonEmpty(t *testing.T) {
	sets := Migrations()
	if len(sets) == 0 {
		t.Fatal("no shard migration set is registered")
	}
	modules := make(map[string]bool)
	for _, set := range sets {
		if len(set) == 0 {
			t.Fatal("a registered shard has no migrations")
		}
		for _, migration := range set {
			if migration.Module == "" {
				t.Fatal("a migration has no module namespace")
			}
			modules[migration.Module] = true
		}
	}
	if len(modules) != len(sets) {
		t.Fatalf("migration sets %d and modules %d disagree", len(sets), len(modules))
	}
}

// TestRegisterAndMigrate applies every registered shard to a fresh node
// database and checks the resulting schema versions and idempotency.
func TestRegisterAndMigrate(t *testing.T) {
	ctx := context.Background()
	db, err := nodedb.Open(ctx, nodedb.Config{
		Path:    filepath.Join(t.TempDir(), "node.db"),
		NodeKey: "7",
	})
	if err != nil {
		t.Fatalf("open node database: %v", err)
	}
	defer db.Close()

	if err := Register(db); err != nil {
		t.Fatalf("register shards: %v", err)
	}
	report, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(report.Applied) == 0 {
		t.Fatal("migrate applied no migration")
	}

	for _, module := range Modules() {
		version, err := db.Version(ctx, module)
		if err != nil {
			t.Fatalf("version of %q: %v", module, err)
		}
		if version < 1 {
			t.Fatalf("module %q has schema version %d after migration", module, version)
		}
	}

	// Migrating again must not apply anything: the ledger is already complete.
	second, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if len(second.Applied) != 0 {
		t.Fatalf("second migrate applied %d migrations", len(second.Applied))
	}
}
