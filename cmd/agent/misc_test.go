package main

import "testing"

func TestIsWindowsRestoreRoot(t *testing.T) {
	roots := []string{
		"",
		".",
		`\`,
		`/`,
		`C:\`,
		`C:/`,
		`c:\`,
		`C:`,
		`C:.`,
		`\\server\share`,
		`\\server\share\`,
		`//server/share`,
		`\\?\C:\`,
		`\\.\C:\`,
		`\\?\UNC\server\share`,
		`\\?\UNC\server\share\`,
	}
	for _, path := range roots {
		if !isWindowsRestoreRoot(path) {
			t.Fatalf("expected root %q to be refused", path)
		}
	}

	nonRoots := []string{
		"conf",
		`\nginx`,
		`C:\nginx`,
		`C:/nginx`,
		`C:\nginx\conf`,
		`\\server\share\nginx`,
		`\\server\share\conf\nginx`,
		`\\?\C:\nginx`,
		`\\.\C:\nginx`,
		`\\?\UNC\server\share\nginx`,
		`\\server`,
		`\\server\`,
	}
	for _, path := range nonRoots {
		if isWindowsRestoreRoot(path) {
			t.Fatalf("expected %q not to be a root", path)
		}
	}
}

func TestIsWindowsAbsPath(t *testing.T) {
	valid := []string{
		`C:\`,
		`C:\nginx\conf`,
		`c:/nginx/conf`,
		`\\server\share`,
		`\\?\C:\nginx`,
		`\\.\pipe\nginx`,
		`//server/share`,
	}
	for _, path := range valid {
		if !isWindowsAbsPath(path) {
			t.Fatalf("expected %q to be absolute", path)
		}
	}
	invalid := []string{
		"",
		"nginx",
		"conf/nginx.conf",
		`logs\access.log`,
		`C:`,
		`C:logs`,
		`\nginx`,
		`/nginx`,
	}
	for _, path := range invalid {
		if isWindowsAbsPath(path) {
			t.Fatalf("expected %q not to be absolute", path)
		}
	}
}

func TestIsWindowsNamedPipePath(t *testing.T) {
	valid := []string{
		`\\.\pipe\nginx`,
		`\\.\PIPE\nginx-ui-probe`,
		`\\server\pipe\nginx`,
	}
	for _, path := range valid {
		if !isWindowsNamedPipePath(path) {
			t.Fatalf("expected named pipe %q to be accepted", path)
		}
	}
	invalid := []string{
		"",
		`\\.\pipe`,
		`\\.\pipe\`,
		`\\.\pipe\a\b`,
		`\\server\pipe`,
		`\\server\pipe\`,
		`\\server\share\pipe`,
		`\\?\pipe\nginx`,
		`\\.\notpipe\nginx`,
		`\\server`,
		`pipe\nginx`,
		`unix:/run/php-fpm.sock`,
	}
	for _, path := range invalid {
		if isWindowsNamedPipePath(path) {
			t.Fatalf("expected %q not to be a named pipe", path)
		}
	}
}

func TestIsWindowsUNCPath(t *testing.T) {
	valid := []string{
		`\\server\share`,
		`\\server\share\`,
		`\\server\share\sock`,
		`\\server\pipe\nginx`,
	}
	for _, path := range valid {
		if !isWindowsUNCPath(path) {
			t.Fatalf("expected UNC path %q to be accepted", path)
		}
	}
	invalid := []string{
		"",
		`\\`,
		`\\server`,
		`\\server\`,
		`\\.\pipe\nginx`,
		`\\?\C:\sock`,
		`\\?\pipe\nginx`,
		`/server/share`,
		`server\share`,
	}
	for _, path := range invalid {
		if isWindowsUNCPath(path) {
			t.Fatalf("expected %q not to be a UNC path", path)
		}
	}
}

func TestIsWindowsLocalSocketPath(t *testing.T) {
	for _, path := range []string{`\\.\pipe\nginx`, `\\server\share\sock`} {
		if !isWindowsLocalSocketPath(path) {
			t.Fatalf("expected %q to be accepted", path)
		}
	}
	for _, path := range []string{`\\.\pipe\`, `\\server`, `/run/php-fpm.sock`} {
		if isWindowsLocalSocketPath(path) {
			t.Fatalf("expected %q not to be accepted", path)
		}
	}
}

func TestContainsFold(t *testing.T) {
	if !containsFold("include Sites-Enabled/*.conf;", "sites-enabled") {
		t.Fatal("expected a case-insensitive match")
	}
	if !containsFold("include conf.d/*.conf;", "CONF.D") {
		t.Fatal("expected a case-insensitive match")
	}
	if containsFold("include sites-available/*.conf;", "sites-enabled") {
		t.Fatal("unexpected match")
	}
}
