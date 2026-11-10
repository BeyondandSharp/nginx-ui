package nodedb

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Migration is one versioned statement set owned by a module namespace.
// Migrations with the same Module are applied in ascending Version order and
// every version is recorded in nodedb_migrations together with its checksum.
type Migration struct {
	// Module namespaces the migration, for example "nginx-management" or
	// "cert-store". It must be non-empty.
	Module string
	// Version is a positive, strictly increasing integer within the module.
	Version int64
	// Name is a short human-readable description of the change.
	Name string
	// SQL holds one or more SQLite statements executed in order inside the
	// migration transaction.
	SQL []string
}

// AppliedMigration is one row of the nodedb_migrations ledger.
type AppliedMigration struct {
	// Module is the migration namespace.
	Module string
	// Version is the applied schema version.
	Version int64
	// Name is the registered migration name.
	Name string
	// Checksum is the hex SHA-256 of the registered migration.
	Checksum string
	// AppliedAt is the UTC time recorded when the migration was applied.
	AppliedAt time.Time
}

// MigrationReport summarizes one Migrate call.
type MigrationReport struct {
	// Applied lists the migrations applied by this call. It is empty when the
	// database was already up to date.
	Applied []AppliedMigration
	// Versions maps every module with a ledger row to its highest applied
	// version after the call.
	Versions map[string]int64
}

// checksum returns the stable SHA-256 of a migration definition. Module,
// version, name and every SQL statement contribute, so changing either the
// name or the statement text of an applied migration is detected as drift.
func (m Migration) checksum() string {
	hash := sha256.New()
	writeField := func(value string) {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	writeField(m.Module)
	writeField(strconv.FormatInt(m.Version, 10))
	writeField(m.Name)
	for _, statement := range m.SQL {
		writeField(statement)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// RegisterMigrations adds migrations to the per-database, in-memory registry.
// Versions within a module must be strictly increasing across calls; a
// duplicate module+version pair or a non-monotonic version returns
// ErrMigrationOrder. Registration does not touch the database.
func RegisterMigrations(db *DB, migrations ...Migration) error {
	if db == nil {
		return errors.New("nodedb: register migrations: db is nil")
	}
	if len(migrations) == 0 {
		return nil
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	last := make(map[string]int64, len(db.migrations)+len(migrations))
	for module, registered := range db.migrations {
		if len(registered) > 0 {
			last[module] = registered[len(registered)-1].Version
		}
	}
	validated := make([]Migration, 0, len(migrations))
	for _, migration := range migrations {
		if err := validateMigration(migration); err != nil {
			return err
		}
		previous, seen := last[migration.Module]
		if seen && migration.Version <= previous {
			return fmt.Errorf("%w: module %q version %d must be greater than %d", ErrMigrationOrder, migration.Module, migration.Version, previous)
		}
		last[migration.Module] = migration.Version
		validated = append(validated, cloneMigration(migration))
	}
	if db.migrations == nil {
		db.migrations = make(map[string][]Migration)
	}
	for _, migration := range validated {
		db.migrations[migration.Module] = append(db.migrations[migration.Module], migration)
	}
	return nil
}

func validateMigration(migration Migration) error {
	if strings.TrimSpace(migration.Module) == "" {
		return errors.New("nodedb: migration module is required")
	}
	if migration.Version <= 0 {
		return fmt.Errorf("nodedb: migration %q version must be positive", migration.Module)
	}
	if strings.TrimSpace(migration.Name) == "" {
		return fmt.Errorf("nodedb: migration %q version %d name is required", migration.Module, migration.Version)
	}
	if len(migration.SQL) == 0 {
		return fmt.Errorf("nodedb: migration %q version %d has no statements", migration.Module, migration.Version)
	}
	for index, statement := range migration.SQL {
		if strings.TrimSpace(statement) == "" {
			return fmt.Errorf("nodedb: migration %q version %d statement %d is empty", migration.Module, migration.Version, index)
		}
	}
	return nil
}

func cloneMigration(migration Migration) Migration {
	cloned := migration
	cloned.SQL = append([]string(nil), migration.SQL...)
	return cloned
}

func (db *DB) registeredMigrations() map[string][]Migration {
	db.mu.Lock()
	defer db.mu.Unlock()
	out := make(map[string][]Migration, len(db.migrations))
	for module, registered := range db.migrations {
		out[module] = append([]Migration(nil), registered...)
	}
	return out
}

// ledgerRow is one nodedb_migrations row read back from the database.
type ledgerRow struct {
	module    string
	version   int64
	name      string
	checksum  string
	appliedAt string
}

func (db *DB) readLedger(ctx context.Context) (map[string]map[int64]ledgerRow, error) {
	rows, err := db.sql.QueryContext(ctx, "SELECT module, version, name, checksum, applied_at FROM nodedb_migrations")
	if err != nil {
		return nil, fmt.Errorf("nodedb: read migration ledger: %w", err)
	}
	defer rows.Close()
	ledger := make(map[string]map[int64]ledgerRow)
	for rows.Next() {
		var row ledgerRow
		if err := rows.Scan(&row.module, &row.version, &row.name, &row.checksum, &row.appliedAt); err != nil {
			return nil, fmt.Errorf("nodedb: read migration ledger: %w", err)
		}
		byVersion := ledger[row.module]
		if byVersion == nil {
			byVersion = make(map[int64]ledgerRow)
			ledger[row.module] = byVersion
		}
		byVersion[row.version] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nodedb: read migration ledger: %w", err)
	}
	return ledger, nil
}

// Migrate applies every registered migration that is not yet recorded in the
// ledger. For each module the registered versions and the applied rows are
// first validated, so checksum drift and a database schema newer than the
// binary fail before any schema change. Each pending migration then runs in its
// own BEGIN IMMEDIATE transaction together with its ledger insert; the ledger
// is re-checked inside that transaction, which makes concurrent Migrate calls
// from multiple processes safe. Migrate is idempotent.
func (db *DB) Migrate(ctx context.Context) (MigrationReport, error) {
	report := MigrationReport{Applied: []AppliedMigration{}, Versions: map[string]int64{}}
	if db.readOnly {
		return report, ErrReadOnly
	}
	registered := db.registeredMigrations()
	ledger, err := db.readLedger(ctx)
	if err != nil {
		return report, err
	}
	modules := make([]string, 0, len(registered))
	for module := range registered {
		modules = append(modules, module)
	}
	sort.Strings(modules)
	for _, module := range modules {
		if ledger[module] == nil {
			ledger[module] = make(map[int64]ledgerRow)
		}
	}

	// Preflight every module before writing anything.
	for _, module := range modules {
		applied := ledger[module]
		migrations := registered[module]
		byVersion := make(map[int64]Migration, len(migrations))
		for _, migration := range migrations {
			byVersion[migration.Version] = migration
		}
		for version := range applied {
			if _, ok := byVersion[version]; !ok {
				return report, fmt.Errorf("%w: module %q version %d is applied but not registered", ErrSchemaNewer, module, version)
			}
		}
		for _, migration := range migrations {
			if row, ok := applied[migration.Version]; ok && row.checksum != migration.checksum() {
				return report, fmt.Errorf("%w: module %q version %d (%s)", ErrChecksumMismatch, migration.Module, migration.Version, migration.Name)
			}
		}
	}

	for _, module := range modules {
		applied := ledger[module]
		for _, migration := range registered[module] {
			if _, ok := applied[migration.Version]; ok {
				continue
			}
			checksum := migration.checksum()
			appliedAt := db.timestamp()
			appliedNow := false
			err := db.immediateTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
				var storedChecksum string
				err := tx.QueryRowContext(ctx,
					"SELECT checksum FROM nodedb_migrations WHERE module = ? AND version = ?",
					migration.Module, migration.Version).Scan(&storedChecksum)
				switch {
				case errors.Is(err, sql.ErrNoRows):
					for _, statement := range migration.SQL {
						if _, err := tx.ExecContext(ctx, statement); err != nil {
							return fmt.Errorf("nodedb: apply migration %q version %d (%s): %w", migration.Module, migration.Version, migration.Name, err)
						}
					}
					if _, err := tx.ExecContext(ctx,
						"INSERT INTO nodedb_migrations (module, version, name, checksum, applied_at) VALUES (?, ?, ?, ?, ?)",
						migration.Module, migration.Version, migration.Name, checksum, appliedAt); err != nil {
						return fmt.Errorf("nodedb: record migration %q version %d: %w", migration.Module, migration.Version, err)
					}
					appliedNow = true
					return nil
				case err != nil:
					return fmt.Errorf("nodedb: re-check migration %q version %d: %w", migration.Module, migration.Version, err)
				case storedChecksum != checksum:
					return fmt.Errorf("%w: module %q version %d (%s)", ErrChecksumMismatch, migration.Module, migration.Version, migration.Name)
				default:
					// Another process applied this migration while this one
					// waited for the write lock, so there is nothing to do.
					return nil
				}
			})
			if err != nil {
				return report, err
			}
			applied[migration.Version] = ledgerRow{
				module:    migration.Module,
				version:   migration.Version,
				name:      migration.Name,
				checksum:  checksum,
				appliedAt: appliedAt,
			}
			if !appliedNow {
				continue
			}
			appliedTime, parseErr := time.Parse(time.RFC3339, appliedAt)
			if parseErr != nil {
				return report, fmt.Errorf("nodedb: parse applied_at: %w", parseErr)
			}
			report.Applied = append(report.Applied, AppliedMigration{
				Module:    migration.Module,
				Version:   migration.Version,
				Name:      migration.Name,
				Checksum:  checksum,
				AppliedAt: appliedTime,
			})
		}
	}

	all, err := db.AppliedMigrations(ctx)
	if err != nil {
		return report, err
	}
	for _, applied := range all {
		if applied.Version > report.Versions[applied.Module] {
			report.Versions[applied.Module] = applied.Version
		}
	}
	return report, nil
}

// Version returns the highest applied version of a module, or zero when the
// module has no ledger row.
func (db *DB) Version(ctx context.Context, module string) (int64, error) {
	var version int64
	err := db.sql.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(version), 0) FROM nodedb_migrations WHERE module = ?", module).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("nodedb: read version for %q: %w", module, err)
	}
	return version, nil
}

// AppliedMigrations returns the ledger ordered by module and ascending version.
func (db *DB) AppliedMigrations(ctx context.Context) ([]AppliedMigration, error) {
	rows, err := db.sql.QueryContext(ctx,
		"SELECT module, version, name, checksum, applied_at FROM nodedb_migrations ORDER BY module ASC, version ASC")
	if err != nil {
		return nil, fmt.Errorf("nodedb: list applied migrations: %w", err)
	}
	defer rows.Close()
	applied := make([]AppliedMigration, 0)
	for rows.Next() {
		var (
			item      AppliedMigration
			appliedAt string
		)
		if err := rows.Scan(&item.Module, &item.Version, &item.Name, &item.Checksum, &appliedAt); err != nil {
			return nil, fmt.Errorf("nodedb: list applied migrations: %w", err)
		}
		parsed, err := time.Parse(time.RFC3339, appliedAt)
		if err != nil {
			return nil, fmt.Errorf("nodedb: parse applied_at %q: %w", appliedAt, err)
		}
		item.AppliedAt = parsed
		applied = append(applied, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nodedb: list applied migrations: %w", err)
	}
	return applied, nil
}
