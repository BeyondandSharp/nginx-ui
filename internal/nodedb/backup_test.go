package nodedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func migratedDB(t *testing.T, nodeKey string) *DB {
	t.Helper()
	db := openTestDB(t, nodeKey, func(cfg *Config) { cfg.Now = fixedNow })
	migrateAll(t, db, testMigrations()...)
	if err := db.Tx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO items (name) VALUES (?)", "kept")
		return err
	}); err != nil {
		t.Fatalf("insert item: %v", err)
	}
	return db
}

func takeBackup(t *testing.T, db *DB, directory, name string) (string, BackupManifest) {
	t.Helper()
	path := filepath.Join(directory, name)
	manifest, err := db.Backup(context.Background(), path)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	return path, manifest
}

func TestBackupManifestAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := migratedDB(t, "node-a")
	directory := t.TempDir()
	backupPath, manifest := takeBackup(t, db, directory, "node.db")

	if manifest.FormatVersion != FormatVersion {
		t.Errorf("format_version = %q, want %q", manifest.FormatVersion, FormatVersion)
	}
	if manifest.NodeKey != "node-a" {
		t.Errorf("node_key = %q, want node-a", manifest.NodeKey)
	}
	if manifest.CreatedAt != fixedNow().Format(time.RFC3339) {
		t.Errorf("created_at = %q, want %q", manifest.CreatedAt, fixedNow().Format(time.RFC3339))
	}
	if manifest.Size <= 0 {
		t.Errorf("size = %d, want positive", manifest.Size)
	}
	if len(manifest.SHA256) != 64 {
		t.Errorf("sha256 = %q, want 64 hex characters", manifest.SHA256)
	}
	wantModules := map[string]int64{"items": 2, "certs": 1}
	if !maps.Equal(manifest.Modules, wantModules) {
		t.Errorf("modules = %v, want %v", manifest.Modules, wantModules)
	}
	if mode := pathMode(t, backupPath); mode != 0o600 {
		t.Errorf("backup mode = %o, want 600", mode)
	}
	if mode := pathMode(t, ManifestPath(backupPath)); mode != 0o600 {
		t.Errorf("manifest mode = %o, want 600", mode)
	}

	// The documented on-disk manifest uses these exact JSON keys.
	data, err := os.ReadFile(ManifestPath(backupPath))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	wantKeys := []string{"format_version", "node_key", "created_at", "size", "sha256", "modules"}
	if len(fields) != len(wantKeys) {
		t.Errorf("manifest keys = %v, want %v", fields, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := fields[key]; !ok {
			t.Errorf("manifest is missing key %q", key)
		}
	}

	verified, err := VerifyBackup(ctx, backupPath)
	if err != nil {
		t.Fatalf("VerifyBackup: %v", err)
	}
	if verified.SHA256 != manifest.SHA256 || verified.Size != manifest.Size {
		t.Errorf("verified manifest differs from returned manifest")
	}
	if !maps.Equal(verified.Modules, wantModules) {
		t.Errorf("verified modules = %v, want %v", verified.Modules, wantModules)
	}

	restorePath := filepath.Join(directory, "restored", "node.db")
	if err := Restore(backupPath, restorePath); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if mode := pathMode(t, restorePath); mode != 0o600 {
		t.Errorf("restored mode = %o, want 600", mode)
	}
	restored, err := Open(ctx, Config{Path: restorePath, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	defer restored.Close()
	if count := countRows(t, restored, "items"); count != 1 {
		t.Errorf("restored items rows = %d, want 1", count)
	}
	if version, err := restored.Version(ctx, "items"); err != nil || version != 2 {
		t.Errorf("restored items version = %d, %v; want 2, nil", version, err)
	}
	if err := restored.IntegrityCheck(ctx); err != nil {
		t.Errorf("restored IntegrityCheck: %v", err)
	}
}

func TestBackupRefusesOverwrite(t *testing.T) {
	ctx := context.Background()
	db := migratedDB(t, "node-a")
	directory := t.TempDir()

	existing := filepath.Join(directory, "existing.db")
	if err := os.WriteFile(existing, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write existing: %v", err)
	}
	if _, err := db.Backup(ctx, existing); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("Backup over existing file error = %v, want ErrBackupExists", err)
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep me" {
		t.Errorf("existing file changed: %q, %v", data, err)
	}

	manifestOnly := filepath.Join(directory, "manifest-only.db")
	if err := os.WriteFile(ManifestPath(manifestOnly), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if _, err := db.Backup(ctx, manifestOnly); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("Backup with existing manifest error = %v, want ErrBackupExists", err)
	}
	if _, err := os.Stat(manifestOnly); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup file was created despite existing manifest")
	}
}

func TestBackupTamperDetection(t *testing.T) {
	ctx := context.Background()
	db := migratedDB(t, "node-a")
	directory := t.TempDir()

	t.Run("tampered backup data", func(t *testing.T) {
		backupPath, _ := takeBackup(t, db, directory, "data.db")
		data, err := os.ReadFile(backupPath)
		if err != nil {
			t.Fatalf("read backup: %v", err)
		}
		data[len(data)/2] ^= 0xff
		if err := os.WriteFile(backupPath, data, 0o600); err != nil {
			t.Fatalf("write tampered backup: %v", err)
		}
		if _, err := VerifyBackup(ctx, backupPath); !errors.Is(err, ErrBackupCorrupt) {
			t.Fatalf("VerifyBackup error = %v, want ErrBackupCorrupt", err)
		}
		dest := filepath.Join(directory, "tamper-restore", "node.db")
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			t.Fatalf("create restore dir: %v", err)
		}
		if err := os.WriteFile(dest, []byte("old"), 0o600); err != nil {
			t.Fatalf("write dest: %v", err)
		}
		if err := Restore(backupPath, dest); err == nil {
			t.Fatal("Restore of tampered backup succeeded")
		}
		if data, err := os.ReadFile(dest); err != nil || string(data) != "old" {
			t.Errorf("restore destination changed after failed Restore: %q, %v", data, err)
		}
	})

	t.Run("tampered manifest hash", func(t *testing.T) {
		backupPath, _ := takeBackup(t, db, directory, "hash.db")
		manifestPath := ManifestPath(backupPath)
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatalf("read manifest: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatalf("decode manifest: %v", err)
		}
		fields["sha256"], _ = json.Marshal("0000000000000000000000000000000000000000000000000000000000000000")
		tampered, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("encode manifest: %v", err)
		}
		if err := os.WriteFile(manifestPath, tampered, 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := VerifyBackup(ctx, backupPath); !errors.Is(err, ErrBackupCorrupt) {
			t.Fatalf("VerifyBackup error = %v, want ErrBackupCorrupt", err)
		}
	})

	t.Run("missing manifest", func(t *testing.T) {
		backupPath, _ := takeBackup(t, db, directory, "missing.db")
		if err := os.Remove(ManifestPath(backupPath)); err != nil {
			t.Fatalf("remove manifest: %v", err)
		}
		if _, err := VerifyBackup(ctx, backupPath); !errors.Is(err, ErrBackupManifest) {
			t.Fatalf("VerifyBackup error = %v, want ErrBackupManifest", err)
		}
	})

	t.Run("invalid manifest json", func(t *testing.T) {
		backupPath, _ := takeBackup(t, db, directory, "invalid.db")
		if err := os.WriteFile(ManifestPath(backupPath), []byte("not json"), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := VerifyBackup(ctx, backupPath); !errors.Is(err, ErrBackupManifest) {
			t.Fatalf("VerifyBackup error = %v, want ErrBackupManifest", err)
		}
	})
}

func TestRestoreJournalPolicy(t *testing.T) {
	db := migratedDB(t, "node-a")
	directory := t.TempDir()
	backupPath, _ := takeBackup(t, db, directory, "journal.db")

	dest := filepath.Join(directory, "live", "node.db")
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		t.Fatalf("create dest dir: %v", err)
	}
	if err := os.WriteFile(dest, []byte("old"), 0o600); err != nil {
		t.Fatalf("write dest: %v", err)
	}
	if err := os.WriteFile(dest+"-wal", []byte("live data"), 0o600); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	if err := Restore(backupPath, dest); !errors.Is(err, ErrBackupLiveJournal) {
		t.Fatalf("Restore with live journal error = %v, want ErrBackupLiveJournal", err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "old" {
		t.Errorf("destination changed after refused restore: %q, %v", data, err)
	}

	if err := RestoreWithOptions(backupPath, dest, RestoreOptions{AllowLiveJournal: true}); err != nil {
		t.Fatalf("RestoreWithOptions AllowLiveJournal: %v", err)
	}
	if _, err := os.Stat(dest + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale wal was not removed")
	}
	restored, err := Open(context.Background(), Config{Path: dest, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	defer restored.Close()
	if count := countRows(t, restored, "items"); count != 1 {
		t.Errorf("restored items rows = %d, want 1", count)
	}

	staleDest := filepath.Join(directory, "stale", "node.db")
	if err := os.MkdirAll(filepath.Dir(staleDest), 0o700); err != nil {
		t.Fatalf("create stale dir: %v", err)
	}
	if err := os.WriteFile(staleDest, []byte("old"), 0o600); err != nil {
		t.Fatalf("write stale dest: %v", err)
	}
	if err := os.WriteFile(staleDest+"-journal", nil, 0o600); err != nil {
		t.Fatalf("write empty journal: %v", err)
	}
	if err := Restore(backupPath, staleDest); err != nil {
		t.Fatalf("Restore with empty journal: %v", err)
	}
	if _, err := os.Stat(staleDest + "-journal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty journal was not removed")
	}
}

func TestBackupReadOnlyRefused(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := Open(ctx, Config{Path: path, NodeKey: "node-a"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	readOnly, err := Open(ctx, Config{Path: path, NodeKey: "node-a", ReadOnly: true})
	if err != nil {
		t.Fatalf("Open read-only: %v", err)
	}
	defer readOnly.Close()
	if _, err := readOnly.Backup(ctx, filepath.Join(t.TempDir(), "backup.db")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Backup on read-only error = %v, want ErrReadOnly", err)
	}
}
