package fsx

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustWriteFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}

func requireContent(t *testing.T, path, want string) {
	t.Helper()
	if got := mustReadFile(t, path); got != want {
		t.Fatalf("content of %s = %q, want %q", path, got, want)
	}
}

func requireNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist, lstat error = %v", path, err)
	}
}

func requireMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("mode of %s = %o, want %o", path, got, want)
	}
}

func requireSymlink(t *testing.T, path, wantTarget string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink (mode %s)", path, info.Mode())
	}
	target, err := os.Readlink(path)
	if err != nil {
		t.Fatalf("readlink %s: %v", path, err)
	}
	if target != wantTarget {
		t.Fatalf("link %s -> %q, want %q", path, target, wantTarget)
	}
}

func TestWriteReadModesAndNoop(t *testing.T) {
	root := t.TempDir()
	tx := NewTransaction(LocalTarget{}, NewRoots(root))

	path := filepath.Join(root, "site.conf")

	changed, err := tx.Write(path, []byte("hello"), 0)
	if err != nil {
		t.Fatalf("write new file: %v", err)
	}
	if !changed {
		t.Fatal("writing a new file should report changed=true")
	}
	requireContent(t, path, "hello")
	requireMode(t, path, 0o644)

	changed, err = tx.Write(path, []byte("hello"), 0)
	if err != nil {
		t.Fatalf("rewrite identical file: %v", err)
	}
	if changed {
		t.Fatal("writing identical content with mode 0 should report changed=false")
	}

	changed, err = tx.Write(path, []byte("world"), 0o600)
	if err != nil {
		t.Fatalf("write with explicit mode: %v", err)
	}
	if !changed {
		t.Fatal("changing content should report changed=true")
	}
	requireContent(t, path, "world")
	requireMode(t, path, 0o600)

	changed, err = tx.Write(path, []byte("world"), 0)
	if err != nil {
		t.Fatalf("no-op write preserving mode: %v", err)
	}
	if changed {
		t.Fatal("identical content and preserved mode should report changed=false")
	}
	requireMode(t, path, 0o600)

	changed, err = tx.Write(path, []byte("again"), 0)
	if err != nil {
		t.Fatalf("write preserving mode: %v", err)
	}
	if !changed {
		t.Fatal("changing content should report changed=true")
	}
	requireMode(t, path, 0o600)

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	requireNotExist(t, path)
	if changes := tx.Changes(); len(changes) != 0 {
		t.Fatalf("changes after rollback = %+v, want none", changes)
	}
}

func TestWriteThroughSymlinkInPlace(t *testing.T) {
	root := t.TempDir()
	targetPath := filepath.Join(root, "target.conf")
	linkPath := filepath.Join(root, "enabled.conf")
	mustWriteFile(t, targetPath, "original", 0o640)
	if err := os.Symlink("target.conf", linkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	before, err := os.Stat(targetPath)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	changed, err := tx.Write(linkPath, []byte("updated"), 0)
	if err != nil {
		t.Fatalf("write through symlink: %v", err)
	}
	if !changed {
		t.Fatal("write through symlink should report changed=true")
	}

	requireContent(t, targetPath, "updated")
	requireSymlink(t, linkPath, "target.conf")
	requireMode(t, targetPath, 0o640)

	after, err := os.Stat(targetPath)
	if err != nil {
		t.Fatalf("stat target after write: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("in-place write replaced the target file instead of rewriting it")
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	requireContent(t, targetPath, "original")
	requireSymlink(t, linkPath, "target.conf")
	requireMode(t, targetPath, 0o640)
}

func TestWriteRequiresExistingParent(t *testing.T) {
	root := t.TempDir()
	tx := NewTransaction(LocalTarget{}, NewRoots(root))

	path := filepath.Join(root, "missing", "site.conf")
	if _, err := tx.Write(path, []byte("content"), 0); err == nil {
		t.Fatal("write into a missing parent should fail")
	}
	requireNotExist(t, filepath.Join(root, "missing"))
}

func TestRootsContain(t *testing.T) {
	root := t.TempDir()
	roots := NewRoots(root)

	if err := roots.Contain(root); err != nil {
		t.Fatalf("root itself should be allowed: %v", err)
	}
	if err := roots.Contain(filepath.Join(root, "a", "b.conf")); err != nil {
		t.Fatalf("path below root should be allowed: %v", err)
	}
	if err := roots.Contain(root + string(filepath.Separator) + ".." + string(filepath.Separator) + "escape"); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("traversal error = %v, want ErrPathNotAllowed", err)
	}
	if err := roots.Contain("etc/passwd"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("relative path error = %v, want ErrInvalidPath", err)
	}
	if err := roots.Contain("/tmp/nul\x00byte"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("NUL path error = %v, want ErrInvalidPath", err)
	}
	longPath := string(filepath.Separator) + strings.Repeat("a", maxPathLength)
	if err := roots.Contain(longPath); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("over-long path error = %v, want ErrInvalidPath", err)
	}

	if err := NewRoots().Contain(root); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("empty roots error = %v, want ErrPathNotAllowed", err)
	}
	if err := (Roots{"relative"}).Contain(root); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("directly constructed relative root error = %v, want ErrPathNotAllowed", err)
	}
	if got := NewRoots("relative", "", "/tmp/\x00bad"); len(got) != 0 {
		t.Fatalf("NewRoots kept invalid entries: %v", got)
	}

	outside := t.TempDir()
	escapeLink := filepath.Join(root, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatalf("create escape symlink: %v", err)
	}
	if err := roots.Contain(escapeLink); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("symlink escape error = %v, want ErrPathNotAllowed", err)
	}
	if err := roots.Contain(filepath.Join(escapeLink, "file.conf")); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("nested symlink escape error = %v, want ErrPathNotAllowed", err)
	}
}

func TestRootsContainLinkTarget(t *testing.T) {
	root := t.TempDir()
	roots := NewRoots(root)
	linkPath := filepath.Join(root, "enabled", "site.conf")

	if err := roots.ContainLinkTarget(linkPath, "available/site.conf"); err != nil {
		t.Fatalf("relative inside target should be allowed: %v", err)
	}
	if err := roots.ContainLinkTarget(linkPath, filepath.Join(root, "available", "site.conf")); err != nil {
		t.Fatalf("absolute inside target should be allowed: %v", err)
	}
	if err := roots.ContainLinkTarget(linkPath, "../../etc/passwd"); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("escaping relative target error = %v, want ErrPathNotAllowed", err)
	}
	if err := roots.ContainLinkTarget(linkPath, "/etc/passwd"); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("absolute outside target error = %v, want ErrPathNotAllowed", err)
	}
	if err := roots.ContainLinkTarget(linkPath, ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("empty target error = %v, want ErrInvalidPath", err)
	}
	if err := roots.ContainLinkTarget(linkPath, "bad\x00target"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("NUL target error = %v, want ErrInvalidPath", err)
	}
	if err := roots.ContainLinkTarget("relative/link", "inside"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("relative link error = %v, want ErrInvalidPath", err)
	}

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatalf("create escape symlink: %v", err)
	}
	if err := roots.ContainLinkTarget(linkPath, filepath.Join("..", "escape", "file")); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("target through escaping symlink error = %v, want ErrPathNotAllowed", err)
	}
}

func TestSymlinkEscapeWriteRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.conf")
	mustWriteFile(t, victim, "safe", 0o644)

	escape := filepath.Join(root, "escape")
	if err := os.Symlink(victim, escape); err != nil {
		t.Fatalf("create escape symlink: %v", err)
	}

	tx := NewTransaction(LocalTarget{}, NewRoots(root))

	if _, err := tx.Write(escape, []byte("hacked"), 0); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("write through escape link error = %v, want ErrPathNotAllowed", err)
	}
	if _, err := tx.Write(filepath.Join(escape, "child.conf"), []byte("hacked"), 0); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("write below escape link error = %v, want ErrPathNotAllowed", err)
	}
	if err := tx.Symlink(filepath.Join(root, "new.conf"), victim, false); !errors.Is(err, ErrPathNotAllowed) {
		t.Fatalf("symlink to outside error = %v, want ErrPathNotAllowed", err)
	}

	requireContent(t, victim, "safe")
	requireNotExist(t, filepath.Join(root, "new.conf"))
}

func TestDeleteAndMissingHandling(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing.conf")
	existing := filepath.Join(root, "existing.conf")
	mustWriteFile(t, existing, "content", 0o640)

	tx := NewTransaction(LocalTarget{}, NewRoots(root))

	if err := tx.Delete(missing, true); err != nil {
		t.Fatalf("delete missing with missingOK: %v", err)
	}
	if err := tx.Delete(missing, false); err == nil || !os.IsNotExist(err) {
		t.Fatalf("delete missing without missingOK error = %v, want os not-exist", err)
	}

	if err := tx.Delete(existing, false); err != nil {
		t.Fatalf("delete existing: %v", err)
	}
	requireNotExist(t, existing)

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback delete: %v", err)
	}
	requireContent(t, existing, "content")
	requireMode(t, existing, 0o640)
}

func TestRemoveLinkDoesNotFollow(t *testing.T) {
	root := t.TempDir()
	targetPath := filepath.Join(root, "target.conf")
	linkPath := filepath.Join(root, "enabled.conf")
	mustWriteFile(t, targetPath, "payload", 0o644)
	if err := os.Symlink("target.conf", linkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := tx.RemoveLink(linkPath, false); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	requireNotExist(t, linkPath)
	requireContent(t, targetPath, "payload")

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback remove link: %v", err)
	}
	requireSymlink(t, linkPath, "target.conf")
	requireContent(t, targetPath, "payload")
}

func TestRename(t *testing.T) {
	root := t.TempDir()
	from := filepath.Join(root, "from.conf")
	to := filepath.Join(root, "to.conf")
	mustWriteFile(t, from, "A", 0o640)

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := tx.Rename(from, to); err != nil {
		t.Fatalf("rename: %v", err)
	}
	requireNotExist(t, from)
	requireContent(t, to, "A")

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback rename: %v", err)
	}
	requireContent(t, from, "A")
	requireMode(t, from, 0o640)
	requireNotExist(t, to)

	if err := tx.Rename(filepath.Join(root, "missing.conf"), filepath.Join(root, "x.conf")); err == nil || !os.IsNotExist(err) {
		t.Fatalf("rename missing source error = %v, want os not-exist", err)
	}

	overwrite := filepath.Join(root, "overwrite.conf")
	mustWriteFile(t, overwrite, "B", 0o644)
	tx2 := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := tx2.Rename(from, overwrite); err != nil {
		t.Fatalf("rename over existing: %v", err)
	}
	requireNotExist(t, from)
	requireContent(t, overwrite, "A")
	if err := tx2.Rollback(); err != nil {
		t.Fatalf("rollback overwriting rename: %v", err)
	}
	requireContent(t, from, "A")
	requireContent(t, overwrite, "B")
}

func TestSymlinkConflictAndReplace(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.conf")
	bPath := filepath.Join(root, "b.conf")
	linkPath := filepath.Join(root, "current.conf")
	mustWriteFile(t, aPath, "A", 0o644)
	mustWriteFile(t, bPath, "B", 0o644)
	if err := os.Symlink("a.conf", linkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := tx.Symlink(linkPath, "b.conf", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("symlink conflict error = %v, want ErrConflict", err)
	}
	requireSymlink(t, linkPath, "a.conf")

	if err := tx.Symlink(linkPath, "b.conf", true); err != nil {
		t.Fatalf("replace symlink: %v", err)
	}
	requireSymlink(t, linkPath, "b.conf")

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback replace symlink: %v", err)
	}
	requireSymlink(t, linkPath, "a.conf")

	createdLink := filepath.Join(root, "created.conf")
	txCreated := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := txCreated.Symlink(createdLink, "a.conf", false); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	requireSymlink(t, createdLink, "a.conf")
	if err := txCreated.Rollback(); err != nil {
		t.Fatalf("rollback created symlink: %v", err)
	}
	requireNotExist(t, createdLink)

	plainFile := filepath.Join(root, "plain.conf")
	mustWriteFile(t, plainFile, "content", 0o640)
	txReplaceFile := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := txReplaceFile.Symlink(plainFile, "a.conf", true); err != nil {
		t.Fatalf("replace regular file with symlink: %v", err)
	}
	requireSymlink(t, plainFile, "a.conf")
	if err := txReplaceFile.Rollback(); err != nil {
		t.Fatalf("rollback file replaced by symlink: %v", err)
	}
	requireContent(t, plainFile, "content")
	requireMode(t, plainFile, 0o640)

	txInvalid := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := txInvalid.Symlink(filepath.Join(root, "bad.conf"), "", false); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("empty link target error = %v, want ErrInvalidPath", err)
	}
	if err := txInvalid.Symlink(filepath.Join(root, "bad.conf"), "a\x00b", false); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("NUL link target error = %v, want ErrInvalidPath", err)
	}
}

func TestMkdirRollbackRemovesOnlyCreatedDirs(t *testing.T) {
	root := t.TempDir()
	existingDir := filepath.Join(root, "existing")
	if err := os.MkdirAll(existingDir, 0o755); err != nil {
		t.Fatalf("create existing dir: %v", err)
	}

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if err := tx.Mkdir(existingDir, 0o755); err != nil {
		t.Fatalf("mkdir existing: %v", err)
	}

	created := filepath.Join(existingDir, "new", "deep")
	if err := tx.Mkdir(created, 0o700); err != nil {
		t.Fatalf("mkdir created chain: %v", err)
	}
	for _, dir := range []string{filepath.Join(existingDir, "new"), created} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("expected created directory %s, stat error = %v", dir, err)
		}
	}
	if len(tx.createdDirs) != 2 {
		t.Fatalf("recorded created dirs = %v, want 2 entries", tx.createdDirs)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback mkdir: %v", err)
	}
	if _, err := os.Stat(existingDir); err != nil {
		t.Fatalf("pre-existing directory must survive rollback: %v", err)
	}
	requireNotExist(t, filepath.Join(existingDir, "new"))
}

func TestRollbackRestoresOriginalState(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	sub := filepath.Join(keep, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("create keep/sub: %v", err)
	}

	aPath := filepath.Join(keep, "a.txt")
	bPath := filepath.Join(keep, "b.txt")
	cPath := filepath.Join(sub, "c.txt")
	dPath := filepath.Join(sub, "d.txt")
	mustWriteFile(t, aPath, "A", 0o640)
	mustWriteFile(t, bPath, "B", 0o644)
	mustWriteFile(t, cPath, "C", 0o644)

	newDir := filepath.Join(keep, "new", "deep")
	newFile := filepath.Join(newDir, "file.txt")
	linkPath := filepath.Join(keep, "current.txt")

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if _, err := tx.Write(aPath, []byte("A2"), 0); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := tx.Delete(bPath, false); err != nil {
		t.Fatalf("delete b: %v", err)
	}
	if err := tx.Mkdir(newDir, 0o700); err != nil {
		t.Fatalf("mkdir new dir: %v", err)
	}
	if _, err := tx.Write(newFile, []byte("new"), 0o600); err != nil {
		t.Fatalf("write new file: %v", err)
	}
	if err := tx.Rename(cPath, dPath); err != nil {
		t.Fatalf("rename c to d: %v", err)
	}
	if err := tx.Symlink(linkPath, "a.txt", false); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	requireContent(t, aPath, "A")
	requireMode(t, aPath, 0o640)
	requireContent(t, bPath, "B")
	requireContent(t, cPath, "C")
	requireNotExist(t, dPath)
	requireNotExist(t, linkPath)
	requireNotExist(t, filepath.Join(keep, "new"))
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("pre-existing dir keep must survive: %v", err)
	}
	if changes := tx.Changes(); len(changes) != 0 {
		t.Fatalf("changes after rollback = %+v, want none", changes)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("second rollback should be a no-op: %v", err)
	}
}

func TestDuplicateWritesSnapshotOnce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "site.conf")
	mustWriteFile(t, path, "original", 0o644)

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if _, err := tx.Write(path, []byte("one"), 0); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := tx.Write(path, []byte("two"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}

	if len(tx.snapshots) != 1 {
		t.Fatalf("snapshots = %d, want 1", len(tx.snapshots))
	}
	if len(tx.order) != 1 {
		t.Fatalf("snapshot order = %d entries, want 1", len(tx.order))
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	requireContent(t, path, "original")
	requireMode(t, path, 0o644)
}

func TestChangesReportPathLevelEffects(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "site.conf")
	renamed := filepath.Join(root, "renamed.conf")
	link := filepath.Join(root, "enabled.conf")
	dir := filepath.Join(root, "sites")

	tx := NewTransaction(LocalTarget{}, NewRoots(root))
	if _, err := tx.Write(path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := tx.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := tx.Rename(path, renamed); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := tx.Symlink(link, "renamed.conf", false); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	sum := sha256.Sum256([]byte("hello"))
	wantDigest := hex.EncodeToString(sum[:])
	changes := tx.Changes()

	found := map[string]bool{}
	for _, change := range changes {
		found[change.Type+" "+change.Path] = true
		if change.Type == changeWrite && change.Path == path {
			if change.Size != int64(len("hello")) || change.SHA256 != wantDigest {
				t.Fatalf("write change metadata = %+v, want size %d sha %s", change, len("hello"), wantDigest)
			}
		}
	}
	for _, key := range []string{
		changeWrite + " " + path,
		changeMkdir + " " + dir,
		changeDelete + " " + path,
		changeWrite + " " + renamed,
		changeSymlink + " " + link,
	} {
		if !found[key] {
			t.Fatalf("missing change %q in %+v", key, changes)
		}
	}
}
