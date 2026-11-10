package nodedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// FormatVersion is the schema format version stored in nodedb_meta. It is
	// bumped only when the internal tables change shape incompatibly.
	FormatVersion = "nodedb.v1"

	// DefaultBusyTimeout is how long a connection waits for a contended lock
	// when Config.BusyTimeout is zero.
	DefaultBusyTimeout = 5 * time.Second

	metaKeyNodeKey       = "node_key"
	metaKeyFormatVersion = "format_version"

	databaseFilePerm = os.FileMode(0o600)
	databaseDirPerm  = os.FileMode(0o700)

	schemaMeta = `CREATE TABLE IF NOT EXISTS nodedb_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
)`

	schemaMigrations = `CREATE TABLE IF NOT EXISTS nodedb_migrations (
	module TEXT NOT NULL,
	version INTEGER NOT NULL,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	applied_at TEXT NOT NULL,
	PRIMARY KEY (module, version)
)`
)

// Config configures Open.
type Config struct {
	// Path is the database file path. A trailing directory is always a
	// directory, never a database. The parent directory is created with mode
	// 0700 when the database is opened read-write.
	Path string
	// NodeKey identifies the node that owns the database. It must be non-empty
	// and must not contain path separators or be "." or "..".
	NodeKey string
	// Sealer optionally protects secret values stored by module shards. The
	// database layer itself does not encrypt rows.
	Sealer Sealer
	// ReadOnly opens the database with SQLite mode=ro and rejects writes
	// through Tx and the raw handle.
	ReadOnly bool
	// BusyTimeout bounds how long SQLite waits for a contended lock. Zero uses
	// DefaultBusyTimeout; values below one millisecond are raised to one
	// millisecond.
	BusyTimeout time.Duration
	// Now returns the current time for ledger and manifest timestamps. Nil uses
	// time.Now. Timestamps are always stored in UTC.
	Now func() time.Time
}

// DB is an open node database. It is safe for concurrent use by multiple
// goroutines.
type DB struct {
	path        string
	nodeKey     string
	readOnly    bool
	sealer      Sealer
	busyTimeout time.Duration
	now         func() time.Time

	// sql is the primary pool. Explicit transactions on it are BEGIN IMMEDIATE.
	sql *sql.DB
	// read is a deferred, query-only pool used by ReadTx. When the database is
	// read-only, read and sql are the same handle.
	read *sql.DB

	mu         sync.Mutex
	migrations map[string][]Migration
}

// poolMode selects the DSN pragmas for a connection pool.
type poolMode int

const (
	poolWrite poolMode = iota
	poolRead
	poolReadOnly
)

// Open opens or initializes the node database described by cfg.
//
// In read-write mode Open creates the parent directory with mode 0700, creates
// the file with mode 0600 when needed and initializes nodedb_meta with the node
// key and FormatVersion. When the file already belongs to a different node key,
// Open returns ErrNodeKeyMismatch without changing its contents. An existing
// SQLite database without nodedb_meta is refused with ErrInvalidDatabase.
//
// In read-only mode Open never creates or modifies the database. It returns
// ErrNotInitialized for a file that does not exist or has no nodedb base
// schema.
func Open(ctx context.Context, cfg Config) (*DB, error) {
	config, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	if config.ReadOnly {
		return openReadOnly(ctx, config)
	}
	return openReadWrite(ctx, config)
}

// Close closes the underlying connection pools. It is safe to call more than
// once.
func (db *DB) Close() error {
	if db == nil {
		return nil
	}
	var first error
	if db.read != nil && db.read != db.sql {
		if err := db.read.Close(); err != nil {
			first = err
		}
	}
	if db.sql != nil {
		if err := db.sql.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Path returns the absolute database file path.
func (db *DB) Path() string {
	return db.path
}

// NodeKey returns the node key the database belongs to.
func (db *DB) NodeKey() string {
	return db.nodeKey
}

// SQL returns the primary database handle. Modules use it for queries outside
// an explicit transaction. On a read-only database the handle is also
// read-only. Explicit transactions started on it are BEGIN IMMEDIATE.
func (db *DB) SQL() *sql.DB {
	return db.sql
}

// Sealer returns the sealer configured for the database, or nil when the caller
// did not provide one.
func (db *DB) Sealer() Sealer {
	return db.sealer
}

// Tx runs fn inside a BEGIN IMMEDIATE transaction. The transaction is rolled
// back when fn returns an error or panics. A read-only database is rejected
// with ErrReadOnly.
func (db *DB) Tx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	if db.readOnly {
		return ErrReadOnly
	}
	return db.immediateTx(ctx, fn)
}

// ReadTx runs fn inside a deferred, query-only transaction on a separate
// connection pool. The transaction is rolled back when fn returns an error or
// panics. Writes inside fn fail because the pool has query_only enabled.
func (db *DB) ReadTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	tx, err := db.read.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("nodedb: begin read transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("nodedb: commit read transaction: %w", err)
	}
	committed = true
	return nil
}

// IntegrityCheck runs PRAGMA integrity_check on the database and returns
// ErrIntegrityCheck when SQLite reports a problem.
func (db *DB) IntegrityCheck(ctx context.Context) error {
	rows, err := db.sql.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("nodedb: integrity_check: %w", err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("nodedb: integrity_check: %w", err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("nodedb: integrity_check: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrIntegrityCheck, strings.Join(problems, "; "))
	}
	return nil
}

// immediateTx runs fn inside a transaction that acquires the write lock at
// BEGIN. The primary pool is configured with _txlock=immediate, so BeginTx
// maps directly to BEGIN IMMEDIATE.
func (db *DB) immediateTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("nodedb: begin write transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("nodedb: commit write transaction: %w", err)
	}
	committed = true
	return nil
}

// timestamp returns the configured time in UTC and RFC 3339 form.
func (db *DB) timestamp() string {
	return db.now().UTC().Format(time.RFC3339)
}

func normalizeConfig(cfg Config) (Config, error) {
	if strings.TrimSpace(cfg.Path) == "" {
		return cfg, errors.New("nodedb: config path is required")
	}
	if err := validateNodeKey(cfg.NodeKey); err != nil {
		return cfg, err
	}
	absolute, err := filepath.Abs(cfg.Path)
	if err != nil {
		return cfg, fmt.Errorf("nodedb: resolve path: %w", err)
	}
	cfg.Path = absolute
	if cfg.BusyTimeout <= 0 {
		cfg.BusyTimeout = DefaultBusyTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return cfg, nil
}

func openReadWrite(ctx context.Context, cfg Config) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(cfg.Path), databaseDirPerm); err != nil {
		return nil, fmt.Errorf("nodedb: create data directory: %w", err)
	}
	if err := ensureDatabaseFile(cfg.Path); err != nil {
		return nil, err
	}
	// Probe with a read-only connection so a database owned by another node key
	// is rejected without converting it to WAL or touching its contents.
	current, err := probeFile(ctx, cfg.Path, cfg.BusyTimeout)
	if err != nil {
		return nil, err
	}
	if current.hasMeta {
		if current.nodeKey == "" {
			return nil, fmt.Errorf("%w: %s has nodedb_meta without a node key", ErrNotInitialized, cfg.Path)
		}
		if current.nodeKey != cfg.NodeKey {
			return nil, fmt.Errorf("%w: stored %q, requested %q", ErrNodeKeyMismatch, current.nodeKey, cfg.NodeKey)
		}
		if current.formatVersion != "" && current.formatVersion != FormatVersion {
			return nil, fmt.Errorf("%w: stored %q, supported %q", ErrFormatVersionMismatch, current.formatVersion, FormatVersion)
		}
	} else if current.hasUserTables {
		return nil, fmt.Errorf("%w: %s has tables but no nodedb_meta", ErrInvalidDatabase, cfg.Path)
	}

	primary, err := openPool(ctx, cfg.Path, poolWrite, cfg.BusyTimeout)
	if err != nil {
		return nil, err
	}
	db := &DB{
		path:        cfg.Path,
		nodeKey:     cfg.NodeKey,
		sealer:      cfg.Sealer,
		busyTimeout: cfg.BusyTimeout,
		now:         cfg.Now,
		sql:         primary,
	}
	if err := db.bootstrap(ctx); err != nil {
		_ = primary.Close()
		return nil, err
	}
	read, err := openPool(ctx, cfg.Path, poolRead, cfg.BusyTimeout)
	if err != nil {
		_ = primary.Close()
		return nil, err
	}
	db.read = read
	if err := db.quickCheck(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := os.Chmod(cfg.Path, databaseFilePerm); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("nodedb: set database permissions: %w", err)
	}
	return db, nil
}

func openReadOnly(ctx context.Context, cfg Config) (*DB, error) {
	if info, err := os.Stat(cfg.Path); err != nil {
		return nil, fmt.Errorf("nodedb: open read-only: %w", err)
	} else if info.IsDir() {
		return nil, fmt.Errorf("nodedb: open read-only: %s is a directory", cfg.Path)
	}
	pool, err := openPool(ctx, cfg.Path, poolReadOnly, cfg.BusyTimeout)
	if err != nil {
		return nil, err
	}
	current, err := readFingerprint(ctx, pool)
	if err != nil {
		_ = pool.Close()
		return nil, err
	}
	if !current.hasMeta {
		_ = pool.Close()
		if current.hasUserTables {
			return nil, fmt.Errorf("%w: %s has tables but no nodedb_meta", ErrInvalidDatabase, cfg.Path)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotInitialized, cfg.Path)
	}
	if current.nodeKey == "" || !current.hasMigrations {
		_ = pool.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotInitialized, cfg.Path)
	}
	if current.nodeKey != cfg.NodeKey {
		_ = pool.Close()
		return nil, fmt.Errorf("%w: stored %q, requested %q", ErrNodeKeyMismatch, current.nodeKey, cfg.NodeKey)
	}
	if current.formatVersion != FormatVersion {
		_ = pool.Close()
		return nil, fmt.Errorf("%w: stored %q, supported %q", ErrFormatVersionMismatch, current.formatVersion, FormatVersion)
	}
	db := &DB{
		path:        cfg.Path,
		nodeKey:     cfg.NodeKey,
		readOnly:    true,
		sealer:      cfg.Sealer,
		busyTimeout: cfg.BusyTimeout,
		now:         cfg.Now,
		sql:         pool,
		read:        pool,
	}
	if err := db.quickCheck(ctx); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return db, nil
}

// bootstrap creates the base schema and stores the node key and format
// version. It runs in one immediate transaction, so two processes racing to
// initialize the same file serialize on the SQLite write lock.
func (db *DB) bootstrap(ctx context.Context) error {
	return db.immediateTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schemaMeta); err != nil {
			return fmt.Errorf("nodedb: create nodedb_meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, schemaMigrations); err != nil {
			return fmt.Errorf("nodedb: create nodedb_migrations: %w", err)
		}
		if err := ensureMetaValue(ctx, tx, metaKeyNodeKey, db.nodeKey); err != nil {
			return err
		}
		return ensureMetaValue(ctx, tx, metaKeyFormatVersion, FormatVersion)
	})
}

func ensureMetaValue(ctx context.Context, tx *sql.Tx, key, want string) error {
	var got string
	err := tx.QueryRowContext(ctx, "SELECT value FROM nodedb_meta WHERE key = ?", key).Scan(&got)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, "INSERT INTO nodedb_meta (key, value) VALUES (?, ?)", key, want); err != nil {
			return fmt.Errorf("nodedb: store %s: %w", key, err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("nodedb: read %s: %w", key, err)
	case got != want:
		if key == metaKeyNodeKey {
			return fmt.Errorf("%w: stored %q, requested %q", ErrNodeKeyMismatch, got, want)
		}
		return fmt.Errorf("%w: stored %q, supported %q", ErrFormatVersionMismatch, got, want)
	}
	return nil
}

func (db *DB) quickCheck(ctx context.Context) error {
	var result string
	if err := db.sql.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&result); err != nil {
		return fmt.Errorf("nodedb: quick_check: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("nodedb: quick_check failed: %s", result)
	}
	return nil
}

// fingerprint describes what a database file already contains.
type fingerprint struct {
	hasMeta       bool
	hasMigrations bool
	hasUserTables bool
	nodeKey       string
	formatVersion string
}

func probeFile(ctx context.Context, path string, busyTimeout time.Duration) (fingerprint, error) {
	pool, err := openPool(ctx, path, poolReadOnly, busyTimeout)
	if err != nil {
		return fingerprint{}, err
	}
	defer pool.Close()
	return readFingerprint(ctx, pool)
}

func readFingerprint(ctx context.Context, pool *sql.DB) (fingerprint, error) {
	var current fingerprint
	rows, err := pool.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		return current, fmt.Errorf("nodedb: inspect database: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return current, fmt.Errorf("nodedb: inspect database: %w", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Close(); err != nil {
		return current, fmt.Errorf("nodedb: inspect database: %w", err)
	}
	if err := rows.Err(); err != nil {
		return current, fmt.Errorf("nodedb: inspect database: %w", err)
	}
	for _, name := range tables {
		switch name {
		case "nodedb_meta":
			current.hasMeta = true
		case "nodedb_migrations":
			current.hasMigrations = true
		default:
			current.hasUserTables = true
		}
	}
	if !current.hasMeta {
		return current, nil
	}
	metaRows, err := pool.QueryContext(ctx, "SELECT key, value FROM nodedb_meta")
	if err != nil {
		return current, fmt.Errorf("nodedb: read nodedb_meta: %w", err)
	}
	defer metaRows.Close()
	for metaRows.Next() {
		var key, value string
		if err := metaRows.Scan(&key, &value); err != nil {
			return current, fmt.Errorf("nodedb: read nodedb_meta: %w", err)
		}
		switch key {
		case metaKeyNodeKey:
			current.nodeKey = value
		case metaKeyFormatVersion:
			current.formatVersion = value
		}
	}
	if err := metaRows.Err(); err != nil {
		return current, fmt.Errorf("nodedb: read nodedb_meta: %w", err)
	}
	return current, nil
}

func ensureDatabaseFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, databaseFilePerm)
	if err == nil {
		return file.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("nodedb: create database file: %w", err)
	}
	file, err = os.OpenFile(path, os.O_RDWR, databaseFilePerm)
	if err != nil {
		return fmt.Errorf("nodedb: open database file: %w", err)
	}
	return file.Close()
}

func openPool(ctx context.Context, path string, mode poolMode, busyTimeout time.Duration) (*sql.DB, error) {
	pool, err := sql.Open("sqlite", buildDSN(path, mode, busyTimeout))
	if err != nil {
		return nil, fmt.Errorf("nodedb: open %s: %w", path, err)
	}
	// Force one connection so DSN and pragma errors surface here rather than on
	// the first query.
	if err := pool.PingContext(ctx); err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("nodedb: open %s: %w", path, err)
	}
	return pool, nil
}

func buildDSN(path string, mode poolMode, busyTimeout time.Duration) string {
	timeout := busyTimeout.Milliseconds()
	if timeout < 1 {
		timeout = 1
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	query := url.Values{}
	query.Set("_busy_timeout", strconv.FormatInt(timeout, 10))
	query.Add("_pragma", "foreign_keys(ON)")
	switch mode {
	case poolWrite:
		query.Add("_pragma", "journal_mode(WAL)")
		query.Add("_pragma", "synchronous(NORMAL)")
		// Every explicit transaction on this pool is BEGIN IMMEDIATE.
		query.Set("_txlock", "immediate")
	case poolRead:
		query.Add("_pragma", "query_only(1)")
	case poolReadOnly:
		query.Set("mode", "ro")
		query.Add("_pragma", "query_only(1)")
	}
	u.RawQuery = query.Encode()
	return u.String()
}
