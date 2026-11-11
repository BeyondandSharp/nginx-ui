package certnode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// deleteTestRecord writes a certificate/key pair into dir and returns a seed
// record that points at it. The key file is always written; the certificate
// file too, so the cleanup can be asserted with os.Stat.
func deleteTestRecord(t *testing.T, dir, name string, autoCert int) SeedCertificate {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	certPath := filepath.Join(dir, name+".pem")
	keyPath := filepath.Join(dir, name+".key")
	if err := os.WriteFile(certPath, []byte("CERT"), 0o644); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, []byte("KEY"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return SeedCertificate{
		UID:                   testUIDA,
		Name:                  name,
		Filename:              name + ".conf",
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		AutoCert:              autoCert,
	}
}

// seedDeleteRecord writes one record through the normal seed path so the
// version and payload handling stay realistic.
func seedDeleteRecord(t *testing.T, node *Node, record SeedCertificate) {
	t.Helper()
	if _, err := node.Seed(context.Background(), SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
}

func requireFileExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file %s is missing: %v", path, err)
	}
}

func requireFileMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file %s still exists (err = %v)", path, err)
	}
}

// TestDeleteRecordOnlyKeepsFiles covers the default delete_files=false
// behavior: the record is gone and the recorded files stay.
func TestDeleteRecordOnlyKeepsFiles(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	record := deleteTestRecord(t, t.TempDir(), "keep", 1)
	seedDeleteRecord(t, node, record)

	result, err := node.Delete(ctx, DeleteQuery{UID: record.UID})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !result.OK || result.UID != record.UID {
		t.Fatalf("result = %+v", result)
	}
	if len(result.DeletedFiles) != 0 || result.DeletedDir != "" || len(result.Skipped) != 0 {
		t.Fatalf("record-only delete reported cleanup: %+v", result)
	}
	if _, err := node.Get(ctx, GetQuery{UID: record.UID}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("Get deleted record error = %v, want ErrNotFound", err)
	}
	requireFileExists(t, record.SSLCertificatePath)
	requireFileExists(t, record.SSLCertificateKeyPath)
}

// TestDeleteRemovesFilesUnderAllowedRoot covers the opt-in file cleanup for a
// regular (non self-signed) record.
func TestDeleteRemovesFilesUnderAllowedRoot(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	dir := t.TempDir()
	record := deleteTestRecord(t, dir, "remove", 1)
	seedDeleteRecord(t, node, record)

	result, err := node.Delete(ctx, DeleteQuery{
		UID:          record.UID,
		DeleteFiles:  true,
		AllowedRoots: []string{dir},
	})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(result.DeletedFiles) != 2 {
		t.Fatalf("deleted files = %v, want the certificate and the key", result.DeletedFiles)
	}
	if result.DeletedDir != "" {
		t.Fatalf("deleted dir = %q, want none for a regular record", result.DeletedDir)
	}
	requireFileMissing(t, record.SSLCertificatePath)
	requireFileMissing(t, record.SSLCertificateKeyPath)
}

// TestDeleteRemovesSelfSignedDirectory mirrors the controller cleanup rule: a
// self-signed auto-cert whose files share one directory below an allowed root
// loses that whole directory.
func TestDeleteRemovesSelfSignedDirectory(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "selfsigned.example.com")
	record := deleteTestRecord(t, dir, "selfsigned", AutoCertSelfSigned)
	seedDeleteRecord(t, node, record)

	result, err := node.Delete(ctx, DeleteQuery{
		UID:          record.UID,
		DeleteFiles:  true,
		AllowedRoots: []string{root},
	})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if result.DeletedDir != dir {
		t.Fatalf("deleted dir = %q, want %q", result.DeletedDir, dir)
	}
	if len(result.DeletedFiles) != 2 {
		t.Fatalf("deleted files = %v, want both recorded files", result.DeletedFiles)
	}
	requireFileMissing(t, dir)
}

// TestDeleteKeepsSelfSignedDirectoryAtRoot pins the containment guard: the
// allowed root itself is never removed, even when the record is self-signed and
// its files sit directly in it.
func TestDeleteKeepsSelfSignedDirectoryAtRoot(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	root := t.TempDir()
	record := deleteTestRecord(t, root, "rooted", AutoCertSelfSigned)
	seedDeleteRecord(t, node, record)

	result, err := node.Delete(ctx, DeleteQuery{
		UID:          record.UID,
		DeleteFiles:  true,
		AllowedRoots: []string{root},
	})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if result.DeletedDir != "" {
		t.Fatalf("deleted dir = %q, want the allowed root to be kept", result.DeletedDir)
	}
	if len(result.DeletedFiles) != 2 {
		t.Fatalf("deleted files = %v, want the two files removed individually", result.DeletedFiles)
	}
	requireFileExists(t, root)
	requireFileMissing(t, record.SSLCertificatePath)
	requireFileMissing(t, record.SSLCertificateKeyPath)
}

// TestDeleteSkipsPathsOutsideAllowedRoots covers the containment failure: the
// record is deleted, the files are kept and the reason is reported.
func TestDeleteSkipsPathsOutsideAllowedRoots(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	record := deleteTestRecord(t, t.TempDir(), "outside", 1)
	seedDeleteRecord(t, node, record)
	otherRoot := t.TempDir()

	result, err := node.Delete(ctx, DeleteQuery{
		UID:          record.UID,
		DeleteFiles:  true,
		AllowedRoots: []string{otherRoot},
	})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(result.DeletedFiles) != 0 {
		t.Fatalf("deleted files = %v, want none", result.DeletedFiles)
	}
	if len(result.Skipped) != 2 {
		t.Fatalf("skipped = %v, want the certificate and key", result.Skipped)
	}
	for _, skip := range result.Skipped {
		if !strings.Contains(skip.Reason, "allowed root") {
			t.Fatalf("skip reason = %q, want it to mention the allowed root", skip.Reason)
		}
	}
	requireFileExists(t, record.SSLCertificatePath)
	requireFileExists(t, record.SSLCertificateKeyPath)
	if _, err := node.Get(ctx, GetQuery{UID: record.UID}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("Get deleted record error = %v, want ErrNotFound", err)
	}
}

// TestDeleteWithoutAllowedRootsKeepsFiles covers the delete_files=true request
// with an empty roots list: the record is deleted but nothing is removed.
func TestDeleteWithoutAllowedRootsKeepsFiles(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	record := deleteTestRecord(t, t.TempDir(), "noroot", 1)
	seedDeleteRecord(t, node, record)

	result, err := node.Delete(ctx, DeleteQuery{UID: record.UID, DeleteFiles: true})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(result.DeletedFiles) != 0 || len(result.Skipped) != 2 {
		t.Fatalf("result = %+v, want two skips and no deletion", result)
	}
	for _, skip := range result.Skipped {
		if !strings.Contains(skip.Reason, "no allowed roots") {
			t.Fatalf("skip reason = %q", skip.Reason)
		}
	}
	requireFileExists(t, record.SSLCertificatePath)
	requireFileExists(t, record.SSLCertificateKeyPath)
}

// TestDeleteMissingRecord pins the not-found behavior and the legacy id
// resolution of a successful delete.
func TestDeleteMissingRecord(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	if _, err := node.Delete(ctx, DeleteQuery{UID: testUIDA}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("missing delete error = %v, want ErrNotFound", err)
	}

	record := deleteTestRecord(t, t.TempDir(), "legacy", 1)
	legacyID := int64(55)
	record.LegacyID = &legacyID
	seedDeleteRecord(t, node, record)
	result, err := node.Delete(ctx, DeleteQuery{LegacyID: &legacyID})
	if err != nil {
		t.Fatalf("Delete by legacy id: %v", err)
	}
	if result.UID != record.UID {
		t.Fatalf("deleted uid = %q, want %q", result.UID, record.UID)
	}
}

// TestDeleteVersionConflictKeepsFiles proves the version guard runs before any
// cleanup: a stale delete reports the conflict and leaves the files alone.
func TestDeleteVersionConflictKeepsFiles(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	ctx := context.Background()
	record := deleteTestRecord(t, t.TempDir(), "stale", 1)
	seedDeleteRecord(t, node, record)
	view, err := node.Get(ctx, GetQuery{UID: record.UID})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	stale := view.Version + 10

	_, err = node.Delete(ctx, DeleteQuery{
		UID:          record.UID,
		IfVersion:    &stale,
		DeleteFiles:  true,
		AllowedRoots: []string{filepath.Dir(record.SSLCertificatePath)},
	})
	if !errors.Is(err, certshard.ErrVersionConflict) {
		t.Fatalf("stale delete error = %v, want ErrVersionConflict", err)
	}
	requireFileExists(t, record.SSLCertificatePath)
	requireFileExists(t, record.SSLCertificateKeyPath)
	if _, err := node.Get(ctx, GetQuery{UID: record.UID}); err != nil {
		t.Fatalf("record must survive a stale delete: %v", err)
	}
}
