package filetree

import (
	"errors"
	"fmt"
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
