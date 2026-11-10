package nodedb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// backupManifestSuffix is appended to the backup path to form the sidecar
// manifest path.
const backupManifestSuffix = ".manifest.json"

// BackupManifest is the content of the sidecar JSON file written next to a
// backup. It is also returned by Backup and VerifyBackup.
type BackupManifest struct {
	// FormatVersion is the nodedb format version of the snapshot.
	FormatVersion string `json:"format_version"`
	// NodeKey is the node key stored in the snapshot.
	NodeKey string `json:"node_key"`
	// CreatedAt is the UTC RFC 3339 time at which the backup was taken.
	CreatedAt string `json:"created_at"`
	// Size is the size of the backup file in bytes.
	Size int64 `json:"size"`
	// SHA256 is the lowercase hex SHA-256 of the whole backup file.
	SHA256 string `json:"sha256"`
	// Modules maps every module namespace to its highest applied schema
	// version in the snapshot.
	Modules map[string]int64 `json:"modules"`
}

// ManifestPath returns the sidecar manifest path for a backup file:
// <backupPath>.manifest.json.
func ManifestPath(backupPath string) string {
	return backupPath + backupManifestSuffix
}

// RestoreOptions customizes RestoreWithOptions.
type RestoreOptions struct {
	// AllowLiveJournal permits replacing a destination that has a non-empty
	// "-wal" or "-journal" sidecar. Callers must stop every process that has
	// the destination open; the stale sidecars are removed before the rename.
	AllowLiveJournal bool
}

// Backup writes a consistent snapshot of the database to dest using VACUUM
// INTO and writes ManifestPath(dest) with its metadata. The destination and its
// manifest must not exist; otherwise Backup returns ErrBackupExists. Both files
// are created with mode 0600. A read-only database is rejected with
// ErrReadOnly.
func (db *DB) Backup(ctx context.Context, dest string) (BackupManifest, error) {
	var manifest BackupManifest
	if db.readOnly {
		return manifest, ErrReadOnly
	}
	if strings.TrimSpace(dest) == "" {
		return manifest, errors.New("nodedb: backup destination is required")
	}
	absolute, err := filepath.Abs(dest)
	if err != nil {
		return manifest, fmt.Errorf("nodedb: resolve backup path: %w", err)
	}
	dest = absolute
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, databaseDirPerm); err != nil {
		return manifest, fmt.Errorf("nodedb: create backup directory: %w", err)
	}
	if err := requireAbsent(dest); err != nil {
		return manifest, err
	}
	if err := requireAbsent(ManifestPath(dest)); err != nil {
		return manifest, err
	}
	if _, err := db.sql.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
		_ = os.Remove(dest)
		return manifest, fmt.Errorf("nodedb: backup: %w", err)
	}
	cleaned := false
	defer func() {
		if !cleaned {
			_ = os.Remove(dest)
			_ = os.Remove(ManifestPath(dest))
		}
	}()
	if err := os.Chmod(dest, databaseFilePerm); err != nil {
		return manifest, fmt.Errorf("nodedb: set backup permissions: %w", err)
	}
	// Read the node key and schema versions from the snapshot itself, so the
	// manifest describes exactly what was written.
	snapshot, err := Open(ctx, Config{
		Path:        dest,
		NodeKey:     db.nodeKey,
		ReadOnly:    true,
		BusyTimeout: db.busyTimeout,
		Now:         db.now,
	})
	if err != nil {
		return manifest, fmt.Errorf("nodedb: inspect backup snapshot: %w", err)
	}
	if err := snapshot.IntegrityCheck(ctx); err != nil {
		_ = snapshot.Close()
		return manifest, fmt.Errorf("nodedb: verify backup snapshot: %w", err)
	}
	applied, err := snapshot.AppliedMigrations(ctx)
	if err != nil {
		_ = snapshot.Close()
		return manifest, err
	}
	if err := snapshot.Close(); err != nil {
		return manifest, err
	}
	versions := make(map[string]int64, len(applied))
	for _, item := range applied {
		if item.Version > versions[item.Module] {
			versions[item.Module] = item.Version
		}
	}
	size, digest, err := hashFile(dest)
	if err != nil {
		return manifest, err
	}
	manifest = BackupManifest{
		FormatVersion: FormatVersion,
		NodeKey:       db.nodeKey,
		CreatedAt:     db.timestamp(),
		Size:          size,
		SHA256:        digest,
		Modules:       versions,
	}
	if err := writeBackupManifest(ManifestPath(dest), manifest); err != nil {
		return manifest, err
	}
	cleaned = true
	return manifest, nil
}

// VerifyBackup validates the sidecar manifest, size and SHA-256 of a backup,
// opens the snapshot read-only and runs PRAGMA integrity_check and a schema
// version comparison against the manifest. A missing or invalid manifest
// returns ErrBackupManifest; any mismatch returns ErrBackupCorrupt.
func VerifyBackup(ctx context.Context, backupPath string) (BackupManifest, error) {
	var manifest BackupManifest
	absolute, err := filepath.Abs(backupPath)
	if err != nil {
		return manifest, fmt.Errorf("nodedb: resolve backup path: %w", err)
	}
	manifest, err = readBackupManifest(ManifestPath(absolute))
	if err != nil {
		return manifest, err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return manifest, fmt.Errorf("%w: %s: %v", ErrBackupCorrupt, absolute, err)
	}
	if info.Size() != manifest.Size {
		return manifest, fmt.Errorf("%w: size %d does not match manifest %d", ErrBackupCorrupt, info.Size(), manifest.Size)
	}
	size, digest, err := hashFile(absolute)
	if err != nil {
		return manifest, err
	}
	if size != manifest.Size || !strings.EqualFold(digest, manifest.SHA256) {
		return manifest, fmt.Errorf("%w: SHA-256 does not match manifest", ErrBackupCorrupt)
	}
	snapshot, err := Open(ctx, Config{
		Path:        absolute,
		NodeKey:     manifest.NodeKey,
		ReadOnly:    true,
		BusyTimeout: DefaultBusyTimeout,
	})
	if err != nil {
		return manifest, fmt.Errorf("%w: open snapshot: %v", ErrBackupCorrupt, err)
	}
	integrityErr := snapshot.IntegrityCheck(ctx)
	if integrityErr == nil {
		applied, err := snapshot.AppliedMigrations(ctx)
		if err != nil {
			integrityErr = err
		} else {
			versions := make(map[string]int64, len(applied))
			for _, item := range applied {
				if item.Version > versions[item.Module] {
					versions[item.Module] = item.Version
				}
			}
			if !maps.Equal(versions, manifest.Modules) {
				integrityErr = fmt.Errorf("%w: schema versions do not match manifest", ErrBackupCorrupt)
			}
		}
	}
	if closeErr := snapshot.Close(); closeErr != nil && integrityErr == nil {
		integrityErr = closeErr
	}
	if integrityErr != nil {
		return manifest, integrityErr
	}
	return manifest, nil
}

// Restore validates the backup and atomically replaces destPath with the
// snapshot. Restore refuses a destination that has a non-empty WAL or rollback
// journal (ErrBackupLiveJournal) unless the caller uses RestoreWithOptions with
// AllowLiveJournal.
func Restore(backupPath, destPath string) error {
	return RestoreWithOptions(backupPath, destPath, RestoreOptions{})
}

// RestoreWithOptions is Restore with an explicit journal policy. The new file is
// written to a temporary file in the destination directory, fsynced, and then
// renamed over the destination; stale sidecars of the destination are removed
// before the rename.
func RestoreWithOptions(backupPath, destPath string, options RestoreOptions) error {
	manifest, err := VerifyBackup(context.Background(), backupPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(destPath) == "" {
		return errors.New("nodedb: restore destination is required")
	}
	source, err := filepath.Abs(backupPath)
	if err != nil {
		return fmt.Errorf("nodedb: resolve backup path: %w", err)
	}
	dest, err := filepath.Abs(destPath)
	if err != nil {
		return fmt.Errorf("nodedb: resolve restore path: %w", err)
	}
	if source == dest {
		return errors.New("nodedb: restore destination must differ from the backup path")
	}
	if err := os.MkdirAll(filepath.Dir(dest), databaseDirPerm); err != nil {
		return fmt.Errorf("nodedb: create restore directory: %w", err)
	}
	if err := checkDestinationJournals(dest, options.AllowLiveJournal); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(dest), ".nodedb-restore-*.tmp")
	if err != nil {
		return fmt.Errorf("nodedb: create restore temp file: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(databaseFilePerm); err != nil {
		_ = temp.Close()
		return fmt.Errorf("nodedb: set restore permissions: %w", err)
	}
	size, digest, err := copyFileHashed(temp, source)
	if err != nil {
		_ = temp.Close()
		return fmt.Errorf("nodedb: copy backup: %w", err)
	}
	if size != manifest.Size || !strings.EqualFold(digest, manifest.SHA256) {
		_ = temp.Close()
		return fmt.Errorf("%w: copied data does not match the manifest", ErrBackupCorrupt)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("nodedb: sync restore temp file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("nodedb: close restore temp file: %w", err)
	}
	if err := removeSidecars(dest); err != nil {
		return err
	}
	if err := os.Rename(tempName, dest); err != nil {
		return fmt.Errorf("nodedb: restore rename: %w", err)
	}
	if err := syncDir(filepath.Dir(dest)); err != nil {
		return err
	}
	return nil
}

func requireAbsent(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%w: %s", ErrBackupExists, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("nodedb: inspect %s: %w", path, err)
	}
	return nil
}

func readBackupManifest(path string) (BackupManifest, error) {
	var manifest BackupManifest
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return manifest, fmt.Errorf("%w: %s is missing", ErrBackupManifest, path)
	}
	if err != nil {
		return manifest, fmt.Errorf("%w: %v", ErrBackupManifest, err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, fmt.Errorf("%w: %v", ErrBackupManifest, err)
	}
	switch {
	case manifest.FormatVersion != FormatVersion:
		return manifest, fmt.Errorf("%w: unsupported format version %q", ErrBackupManifest, manifest.FormatVersion)
	case manifest.NodeKey == "":
		return manifest, fmt.Errorf("%w: node_key is empty", ErrBackupManifest)
	case len(manifest.SHA256) != sha256.Size*2:
		return manifest, fmt.Errorf("%w: sha256 must be %d hex characters", ErrBackupManifest, sha256.Size*2)
	case manifest.Size <= 0:
		return manifest, fmt.Errorf("%w: size must be positive", ErrBackupManifest)
	}
	if _, err := time.Parse(time.RFC3339, manifest.CreatedAt); err != nil {
		return manifest, fmt.Errorf("%w: invalid created_at %q", ErrBackupManifest, manifest.CreatedAt)
	}
	if manifest.Modules == nil {
		manifest.Modules = map[string]int64{}
	}
	return manifest, nil
}

func writeBackupManifest(path string, manifest BackupManifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("nodedb: encode backup manifest: %w", err)
	}
	data = append(data, '\n')
	directory := filepath.Dir(path)
	temp, err := os.CreateTemp(directory, ".nodedb-manifest-*.tmp")
	if err != nil {
		return fmt.Errorf("nodedb: create backup manifest: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(databaseFilePerm); err != nil {
		_ = temp.Close()
		return fmt.Errorf("nodedb: set backup manifest permissions: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("nodedb: write backup manifest: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("nodedb: sync backup manifest: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("nodedb: close backup manifest: %w", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("nodedb: install backup manifest: %w", err)
	}
	return syncDir(directory)
}

func hashFile(path string) (int64, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, "", fmt.Errorf("nodedb: hash %s: %w", path, err)
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return 0, "", fmt.Errorf("nodedb: hash %s: %w", path, err)
	}
	return size, hex.EncodeToString(hash.Sum(nil)), nil
}

func copyFileHashed(destination *os.File, source string) (int64, string, error) {
	file, err := os.Open(source)
	if err != nil {
		return 0, "", err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(destination, hash), file)
	if err != nil {
		return 0, "", err
	}
	return size, hex.EncodeToString(hash.Sum(nil)), nil
}

// checkDestinationJournals refuses a destination with a non-empty WAL or
// rollback journal unless the caller explicitly allows it.
func checkDestinationJournals(dest string, allow bool) error {
	live := false
	for _, suffix := range []string{"-wal", "-journal"} {
		info, err := os.Stat(dest + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("nodedb: inspect restore sidecar: %w", err)
		}
		if info.Size() > 0 {
			live = true
		}
	}
	if live && !allow {
		return fmt.Errorf("%w: %s has a non-empty -wal or -journal sidecar; stop writers and retry, or allow the live journal explicitly", ErrBackupLiveJournal, dest)
	}
	return nil
}

func removeSidecars(dest string) error {
	for _, suffix := range []string{"-wal", "-journal", "-shm"} {
		if err := os.Remove(dest + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("nodedb: remove stale sidecar %s: %w", dest+suffix, err)
		}
	}
	return nil
}

func syncDir(directory string) error {
	handle, err := os.Open(directory)
	if err != nil {
		return fmt.Errorf("nodedb: open directory %s: %w", directory, err)
	}
	defer handle.Close()
	if err := handle.Sync(); err != nil {
		return fmt.Errorf("nodedb: sync directory %s: %w", directory, err)
	}
	return nil
}
