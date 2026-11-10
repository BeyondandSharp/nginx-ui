// Package nodedb implements the node-owned SQLite database that stores
// node-local business data. Each node has one database file; the full core
// keeps it under "<data>/node-db/<node-key>/node.db" and an agent keeps it
// under "<module-data>/<node-key>/node.db". The helpers CorePath and AgentPath
// return those locations.
//
// The package is deliberately dependency-light: it uses the standard library
// and the pure-Go SQLite driver modernc.org/sqlite, so node artifacts stay
// CGO-free. It never imports GORM or the core model packages.
//
// # Connections
//
// Open creates the parent directory with mode 0700 and the database file with
// mode 0600. It enables WAL, the configured busy timeout, foreign keys and
// synchronous=NORMAL, and it stores the node key and the format version in
// nodedb_meta. Opening a database that belongs to a different node key fails
// with ErrNodeKeyMismatch before anything is changed. A read-only database is
// opened with SQLite mode=ro plus query_only, and the write helpers reject it
// with ErrReadOnly.
//
// Tx runs a BEGIN IMMEDIATE transaction so a writer acquires the write lock up
// front and does not fail when it upgrades a deferred transaction. ReadTx uses
// a separate deferred, query-only connection pool so read transactions never
// take the write lock.
//
// # Migrations
//
// Migrations are namespaced per module, registered in memory with
// RegisterMigrations and applied by Migrate in ascending version order. Every
// migration, including its ledger insert, runs in its own immediate
// transaction. An already-applied migration whose checksum drifted fails with
// ErrChecksumMismatch without changing anything. Migrate is idempotent and
// serializes concurrent processes on the SQLite write lock; each transaction
// re-checks the ledger before applying a migration.
//
// # Backup and restore
//
// Backup runs VACUUM INTO, refuses to overwrite an existing destination and
// writes a sidecar JSON manifest (format version, node key, creation time,
// size, SHA-256 and the per-module schema versions). VerifyBackup checks the
// manifest, the size and hash, then opens the snapshot read-only and runs
// PRAGMA integrity_check. Restore verifies the backup and atomically replaces
// the destination through a temporary file in the destination directory
// followed by fsync and rename.
//
// Restore policy: a destination with a non-empty "-wal" or "-journal" sidecar
// is treated as live and is refused with ErrBackupLiveJournal so a running
// database is never replaced under its owner. Callers that have stopped every
// process using the destination may pass RestoreOptions{AllowLiveJournal:
// true}, in which case the stale sidecars are removed before the rename. The
// guard can only detect a sidecar with data; callers must still stop writers
// before restoring.
//
// # Secrets
//
// Optional values are encrypted with an AES-256-GCM Sealer. NewAESSealer
// builds one from a 32-byte key; Seal emits "nodedb:v1:" followed by a
// base64url payload of a random 96-bit nonce and the ciphertext. Open rejects
// malformed input with ErrSealedMalformed and authentication failures (wrong
// key or tampering, which GCM cannot distinguish) with ErrDecrypt.
package nodedb
