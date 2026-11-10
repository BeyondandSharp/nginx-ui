package nodedb

import "errors"

// Errors returned by the package. Most failures wrap one of these sentinels
// with additional context, so callers should match them with errors.Is.
var (
	// ErrInvalidNodeKey reports a missing or unsafe node key.
	ErrInvalidNodeKey = errors.New("nodedb: invalid node key")
	// ErrNodeKeyMismatch reports that the node key stored in the database
	// differs from the configured one.
	ErrNodeKeyMismatch = errors.New("nodedb: node key mismatch")
	// ErrFormatVersionMismatch reports that the database format version is not
	// the one this package supports.
	ErrFormatVersionMismatch = errors.New("nodedb: format version mismatch")
	// ErrNotInitialized reports that a database exists but does not contain the
	// nodedb base schema.
	ErrNotInitialized = errors.New("nodedb: database is not initialized")
	// ErrInvalidDatabase reports an existing SQLite database that was not
	// created by this package.
	ErrInvalidDatabase = errors.New("nodedb: not a node database")
	// ErrReadOnly reports a write against a database opened read-only.
	ErrReadOnly = errors.New("nodedb: database is read-only")
	// ErrMigrationOrder reports a duplicate module+version pair or a version
	// that is not greater than the previously registered one.
	ErrMigrationOrder = errors.New("nodedb: migration order violation")
	// ErrChecksumMismatch reports that the checksum of an already-applied
	// migration differs from the registered one.
	ErrChecksumMismatch = errors.New("nodedb: migration checksum mismatch")
	// ErrSchemaNewer reports that the database contains an applied migration
	// version that is not registered in this process; the binary is older than
	// the database.
	ErrSchemaNewer = errors.New("nodedb: database schema is newer than the registered migrations")
	// ErrIntegrityCheck reports a failed PRAGMA integrity_check.
	ErrIntegrityCheck = errors.New("nodedb: integrity check failed")
	// ErrBackupExists reports that the backup destination or its manifest
	// already exists.
	ErrBackupExists = errors.New("nodedb: backup destination already exists")
	// ErrBackupManifest reports a missing, unreadable or invalid backup sidecar
	// manifest.
	ErrBackupManifest = errors.New("nodedb: backup manifest is missing or invalid")
	// ErrBackupCorrupt reports a backup whose file, size, hash, schema versions
	// or integrity check do not match its manifest.
	ErrBackupCorrupt = errors.New("nodedb: backup is corrupt")
	// ErrBackupLiveJournal reports a restore destination that has a non-empty
	// WAL or rollback journal.
	ErrBackupLiveJournal = errors.New("nodedb: restore destination has a live journal")
	// ErrInvalidKey reports an AES key that is not exactly 32 bytes.
	ErrInvalidKey = errors.New("nodedb: encryption key must be exactly 32 bytes")
	// ErrSealedMalformed reports a sealed value with a missing prefix, invalid
	// base64 or a payload that is too short.
	ErrSealedMalformed = errors.New("nodedb: sealed value is malformed")
	// ErrDecrypt reports an authenticated decryption failure. A wrong key and a
	// tampered ciphertext are indistinguishable with AES-GCM and share this
	// error.
	ErrDecrypt = errors.New("nodedb: decryption failed")
)
