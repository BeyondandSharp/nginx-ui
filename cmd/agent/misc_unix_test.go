//go:build !windows

package main

import "testing"

func TestUnixPlatformHelpers(t *testing.T) {
	for _, path := range []string{"", ".", "/"} {
		if !isRestoreRootPath(path) {
			t.Fatalf("expected %q to be refused as a restore root", path)
		}
	}
	for _, path := range []string{"/etc/nginx", "/nginx", "conf"} {
		if isRestoreRootPath(path) {
			t.Fatalf("expected %q not to be a restore root", path)
		}
	}

	if !acceptsProbeSocketPath("/run/php-fpm.sock") {
		t.Fatal("expected absolute Unix socket path to be accepted")
	}
	for _, path := range []string{`\\.\pipe\nginx`, `\\server\share\sock`, "relative.sock"} {
		if acceptsProbeSocketPath(path) {
			t.Fatalf("expected %q not to be accepted as a socket path", path)
		}
	}

	// Linux behaviour is unchanged: Windows local socket forms stay rejected.
	for _, socket := range []string{`\\.\pipe\nginx`, `\\server\share\sock`, `unix:\\.\pipe\nginx`, `unix:\\server\share\sock`} {
		if _, ok := normalizeProbeSocket(socket); ok {
			t.Fatalf("expected %q to be rejected on Unix", socket)
		}
	}

	if got := resolveNginxPath("/usr/sbin", "logs/access.log"); got != "logs/access.log" {
		t.Fatalf("resolveNginxPath = %q, want the reported path unchanged", got)
	}
	if !pathTextContains("include sites-enabled/*.conf;", "sites-enabled") {
		t.Fatal("expected exact text match")
	}
	if pathTextContains("include Sites-Enabled/*.conf;", "sites-enabled") {
		t.Fatal("Unix path text match must stay case-sensitive")
	}
}
