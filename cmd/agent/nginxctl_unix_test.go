//go:build !windows

package main

import "testing"

func TestUnixNginxControlConstants(t *testing.T) {
	if nginxProcessName != "nginx" {
		t.Fatalf("nginxProcessName = %q, want nginx", nginxProcessName)
	}
	if restartFallbackExitCode != 0 {
		t.Fatalf("restartFallbackExitCode = %d, want 0", restartFallbackExitCode)
	}
	if !useStartStopDaemon {
		t.Fatal("useStartStopDaemon = false on Unix")
	}
}
