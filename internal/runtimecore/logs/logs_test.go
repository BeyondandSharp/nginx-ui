package logs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReaderReadsOnlyAllowedFiles(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "access.log")
	if err := os.WriteFile(logPath, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := New([]string{dir})

	lines, next, size, err := reader.Read(logPath, 0, 2)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(lines) != 2 || lines[0] != "one" || lines[1] != "two" {
		t.Fatalf("lines = %v", lines)
	}
	if next == 0 || next >= size {
		t.Fatalf("next = %d, size = %d", next, size)
	}

	lines, next2, _, err := reader.Read(logPath, next, 10)
	if err != nil {
		t.Fatalf("continue read: %v", err)
	}
	if len(lines) != 1 || lines[0] != "three" || next2 != size {
		t.Fatalf("lines = %v, next = %d, size = %d", lines, next2, size)
	}

	if _, _, _, err := reader.Read(filepath.Join(t.TempDir(), "other.log"), 0, 1); err == nil {
		t.Fatal("outside path was accepted")
	}
}

func TestReaderRejectsSymlinkEscapeAndDirectories(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.log")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.log")
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	reader := New([]string{root})
	if _, _, _, err := reader.Read(link, 0, 1); err == nil {
		t.Fatal("symlink escape was accepted")
	}

	if _, _, _, err := reader.Read(root, 0, 1); err == nil {
		t.Fatal("directory was accepted as a log file")
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTailStreamsAppendedData(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "access.log")
	if err := os.WriteFile(logPath, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := New([]string{dir})
	writer := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- reader.Tail(ctx, logPath, writer, true) }()

	file, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := file.WriteString("new\n"); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(writer.String(), "new") {
			cancel()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	t.Fatalf("tail did not emit appended data; got %q", writer.String())
}

func TestTailWithoutFollowReturns(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "access.log")
	if err := os.WriteFile(logPath, []byte("line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := New([]string{dir})
	if err := reader.Tail(context.Background(), logPath, &lockedBuffer{}, false); err != nil {
		t.Fatalf("tail: %v", err)
	}
}
