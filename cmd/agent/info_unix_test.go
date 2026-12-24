//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
	"testing"
)

// TestLogPathAllowedRefusesFIFO is the non-Windows half of
// TestLogPathAllowed: Windows has no FIFOs, so the FIFO case lives here.
func TestLogPathAllowedRefusesFIFO(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	writeTestFile(t, filepath.Join(logsDir, "access.log"), "access\n", 0o644)
	fifo := filepath.Join(logsDir, "access.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", fifo, err)
	}
	if s.logPathAllowed(fifo) {
		t.Fatalf("a FIFO should be refused")
	}
}
