package filetree

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestIsWindowsDeviceBusyErrno(t *testing.T) {
	for _, errno := range []uint32{5, 32, 1224} {
		if !isWindowsDeviceBusyErrno(errno) {
			t.Fatalf("expected Windows errno %d to count as busy", errno)
		}
	}
	for _, errno := range []uint32{0, 2, 3, 33, 145, 1225} {
		if isWindowsDeviceBusyErrno(errno) {
			t.Fatalf("expected Windows errno %d not to count as busy", errno)
		}
	}
}

func TestIsWindowsTransientPathErrno(t *testing.T) {
	for _, errno := range []uint32{5, 32, 33} {
		if !isWindowsTransientPathErrno(errno) {
			t.Fatalf("expected Windows errno %d to be retried", errno)
		}
	}
	for _, errno := range []uint32{0, 2, 3, 1224} {
		if isWindowsTransientPathErrno(errno) {
			t.Fatalf("expected Windows errno %d not to be retried", errno)
		}
	}
}

func TestWindowsTransientPathError(t *testing.T) {
	if windowsTransientPathError(nil) {
		t.Fatal("nil error must not be transient")
	}
	for _, errno := range []syscall.Errno{5, 32, 33} {
		if !windowsTransientPathError(errno) {
			t.Fatalf("expected errno %d to be transient", errno)
		}
		if !windowsTransientPathError(fmt.Errorf("remove failed: %w", errno)) {
			t.Fatalf("expected wrapped errno %d to be transient", errno)
		}
	}
	if windowsTransientPathError(syscall.Errno(2)) {
		t.Fatal("file-not-found must not be transient")
	}
}

func TestWindowsDeviceBusyError(t *testing.T) {
	if windowsDeviceBusyError(nil) {
		t.Fatal("nil error must not count as busy")
	}
	// The Windows error codes are compared by number, so the unwrapping can
	// be tested on Unix as well.
	for _, errno := range []syscall.Errno{5, 32, 1224} {
		if !windowsDeviceBusyError(errno) {
			t.Fatalf("expected wrapped errno %d to count as busy", errno)
		}
		if !windowsDeviceBusyError(fmt.Errorf("rename failed: %w", errno)) {
			t.Fatalf("expected wrapped errno %d to count as busy", errno)
		}
	}
	if windowsDeviceBusyError(syscall.Errno(2)) {
		t.Fatal("file-not-found must not count as busy")
	}
	if windowsDeviceBusyError(errors.New("sharing violation")) {
		t.Fatal("a plain error without an errno must not count as busy")
	}
}

func TestIsDeviceBusyErrorBackwardsCompatible(t *testing.T) {
	if IsDeviceBusyError(nil) {
		t.Fatal("nil error must not count as busy")
	}
	if !IsDeviceBusyError(syscall.EBUSY) {
		t.Fatal("EBUSY must count as busy")
	}
	if !IsDeviceBusyError(fmt.Errorf("rename a b: device or resource busy")) {
		t.Fatal("the busy message must count as busy")
	}
	if IsDeviceBusyError(errors.New("permission denied")) {
		t.Fatal("an unrelated error must not count as busy")
	}
}

func TestSyncDirectory(t *testing.T) {
	if err := SyncDirectory(t.TempDir()); err != nil {
		t.Fatalf("SyncDirectory: %v", err)
	}
}

func TestWindowsArchiveEntryNameSyntax(t *testing.T) {
	cases := map[string]string{
		`sites-enabled\site.conf`:   "sites-enabled/site.conf",
		`conf.d\nginx-ui.conf`:      "conf.d/nginx-ui.conf",
		"sites-available/site.conf": "sites-available/site.conf",
	}
	for raw, want := range cases {
		if got := windowsArchiveEntryNameSyntax(raw); got != want {
			t.Fatalf("windowsArchiveEntryNameSyntax(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestWindowsSymlinkTargetSyntax(t *testing.T) {
	valid := map[string]string{
		`..\sites-available\site.conf`: "../sites-available/site.conf",
		"../sites-available/site.conf": "../sites-available/site.conf",
		`..\..\outside`:                "../../outside",
		`\\server\share\site.conf`:     "//server/share/site.conf",
	}
	for raw, want := range valid {
		got, ok := windowsSymlinkTargetSyntax(raw)
		if !ok || got != want {
			t.Fatalf("windowsSymlinkTargetSyntax(%q) = %q, %v; want %q, true", raw, got, ok, want)
		}
	}
	for _, raw := range []string{`C:\nginx\conf\site.conf`, `c:/nginx/conf/site.conf`, `C:site.conf`} {
		if _, ok := windowsSymlinkTargetSyntax(raw); ok {
			t.Fatalf("windowsSymlinkTargetSyntax(%q) accepted a volume prefix", raw)
		}
	}
}

func TestWindowsExtractFileMode(t *testing.T) {
	cases := []struct {
		mode os.FileMode
		want os.FileMode
	}{
		{0, 0o644},
		{0o644, 0o644},
		{0o600, 0o600},
		{0o444, 0o644},
		{0o400, 0o600},
		{0o755, 0o755},
		{os.ModeDir | 0o555, 0o755},
	}
	for _, tc := range cases {
		if got := windowsExtractFileMode(tc.mode); got != tc.want {
			t.Fatalf("windowsExtractFileMode(%v) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}
