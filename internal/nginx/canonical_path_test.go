package nginx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCanonicalPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.conf")
	if err := os.WriteFile(target, []byte("server {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.conf")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if got := CanonicalPath(link); got != filepath.Clean(target) {
		t.Fatalf("CanonicalPath(link) = %q, want %q", got, filepath.Clean(target))
	}
	if got := CanonicalPath(filepath.Join(dir, ".", "target.conf")); got != filepath.Clean(target) {
		t.Fatalf("CanonicalPath(clean) = %q, want %q", got, filepath.Clean(target))
	}
}

func TestSamePath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.conf")
	if err := os.WriteFile(target, []byte("server {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.conf")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if !SamePath(target, target) {
		t.Fatal("SamePath should match identical paths")
	}
	if !SamePath(link, target) {
		t.Fatal("SamePath should follow symlinks")
	}
	if SamePath(target, filepath.Join(dir, "other.conf")) {
		t.Fatal("SamePath should not match different files")
	}
}
