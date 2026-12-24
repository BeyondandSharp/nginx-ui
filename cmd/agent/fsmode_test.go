package main

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestFSPathKeyFollowsPlatformRules(t *testing.T) {
	cases := []struct {
		name string
		path string
		goos string
		want string
	}{
		{"windows folds case and separators", `C:\Nginx\Conf\Sites-Enabled\App`, "windows", "c:/nginx/conf/sites-enabled/app"},
		{"linux keeps exact path", "/etc/nginx/Sites-Enabled/App", "linux", "/etc/nginx/Sites-Enabled/App"},
		{"darwin keeps exact path", "/usr/local/etc/nginx/App", "darwin", "/usr/local/etc/nginx/App"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fsPathKey(tc.path, tc.goos); got != tc.want {
				t.Fatalf("fsPathKey(%q, %q) = %q, want %q", tc.path, tc.goos, got, tc.want)
			}
		})
	}
}

func TestFSSamePathFollowsPlatformRules(t *testing.T) {
	if !fsSamePath(`C:\Nginx\Conf\App`, `c:/nginx/conf/app`, "windows") {
		t.Fatalf("Windows paths differing only in case and separators must be equal")
	}
	if fsSamePath(`/etc/nginx/App`, `/etc/nginx/app`, "linux") {
		t.Fatalf("Linux paths differing in case must stay distinct")
	}
	if !fsSamePath(`/etc/nginx/App`, `/etc/nginx/App`, "linux") {
		t.Fatalf("identical Linux paths must be equal")
	}
}

func TestFSPathWithinFollowsPlatformRules(t *testing.T) {
	cases := []struct {
		name      string
		path      string
		directory string
		goos      string
		want      bool
	}{
		{"windows inside with mixed separators and case", `C:\Nginx\conf\sites-enabled\App.conf`, `c:/nginx/conf`, "windows", true},
		{"windows equal to directory", `C:\Nginx\conf`, `c:/nginx/conf`, "windows", true},
		{"windows trailing separator on directory", `C:\Nginx\conf\sites-enabled\App`, `C:/Nginx/conf/`, "windows", true},
		{"windows rejects sibling prefix", `C:\Nginx\conf-other\App`, `C:\Nginx\conf`, "windows", false},
		{"windows drive root", `C:\Nginx\conf`, `C:\`, "windows", true},
		{"linux inside", "/etc/nginx/sites-enabled/app", "/etc/nginx", "linux", true},
		{"linux equal", "/etc/nginx", "/etc/nginx", "linux", true},
		{"linux case sensitive", "/etc/nginx/sites-enabled/App", "/etc/nginx/sites-enabled/app", "linux", false},
		{"linux rejects sibling prefix", "/etc/nginx-other/app", "/etc/nginx", "linux", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fsPathWithin(tc.path, tc.directory, tc.goos); got != tc.want {
				t.Fatalf("fsPathWithin(%q, %q, %q) = %v, want %v",
					tc.path, tc.directory, tc.goos, got, tc.want)
			}
		})
	}
}

func TestFSSameSymlinkTargetFollowsPlatformRules(t *testing.T) {
	cases := []struct {
		name   string
		link   string
		first  string
		second string
		goos   string
		want   bool
	}{
		{"windows mixed separators and case", `C:\nginx\conf\sites-enabled\App`,
			`..\sites-available\App`, `../sites-available/app`, "windows", true},
		{"windows different target", `C:\nginx\conf\sites-enabled\App`,
			`../sites-available/app`, `../sites-available/other`, "windows", false},
		{"linux exact match", "/etc/nginx/sites-enabled/app",
			"../sites-available/app", "../sites-available/app", "linux", true},
		{"linux case sensitive", "/etc/nginx/sites-enabled/app",
			"../sites-available/app", "../sites-available/App", "linux", false},
		{"linux backslash is not a separator", "/etc/nginx/sites-enabled/app",
			`..\sites-available\app`, "../sites-available/app", "linux", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fsSameSymlinkTarget(tc.link, tc.first, tc.second, tc.goos); got != tc.want {
				t.Fatalf("fsSameSymlinkTarget(%q, %q, %q, %q) = %v, want %v",
					tc.link, tc.first, tc.second, tc.goos, got, tc.want)
			}
		})
	}
}

func TestFSTargetCertificateDirNameMapsWildcardOnWindows(t *testing.T) {
	if got := fsTargetCertificateDirName("*.example.com_example.com_EC256", "windows"); got != "#.example.com_example.com_EC256" {
		t.Fatalf("windows wildcard dir = %q", got)
	}
	if got := fsTargetCertificateDirName("example.com_EC256", "windows"); got != "example.com_EC256" {
		t.Fatalf("windows plain dir = %q", got)
	}
	if got := fsTargetCertificateDirName("*.example.com_EC256", "linux"); got != "*.example.com_EC256" {
		t.Fatalf("linux wildcard dir = %q", got)
	}
	if got := fsTargetCertificateDirName("*.example.com_EC256", "darwin"); got != "*.example.com_EC256" {
		t.Fatalf("darwin wildcard dir = %q", got)
	}
}

func TestFSMapCertificatePathMapsDirectoryWildcardOnWindows(t *testing.T) {
	cases := []struct {
		name string
		path string
		goos string
		want string
	}{
		{"windows backslash path", `C:\nginx\ssl\*.example.com_EC256\fullchain.cer`, "windows",
			`C:\nginx\ssl\#.example.com_EC256\fullchain.cer`},
		{"windows slash path", `C:/nginx/ssl/*.example.com_EC256/fullchain.cer`, "windows",
			`C:/nginx/ssl/#.example.com_EC256/fullchain.cer`},
		{"windows directory without wildcard", `C:\nginx\ssl\example.com_EC256\*.cer`, "windows",
			`C:\nginx\ssl\example.com_EC256\*.cer`},
		{"windows no directory", `*.cer`, "windows", `*.cer`},
		{"windows plain path", `C:\nginx\ssl\example.com_EC256\fullchain.cer`, "windows",
			`C:\nginx\ssl\example.com_EC256\fullchain.cer`},
		{"linux keeps wildcard directory", `/etc/nginx/ssl/*.example.com_EC256/fullchain.cer`, "linux",
			`/etc/nginx/ssl/*.example.com_EC256/fullchain.cer`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fsMapCertificatePath(tc.path, tc.goos); got != tc.want {
				t.Fatalf("fsMapCertificatePath(%q, %q) = %q, want %q", tc.path, tc.goos, got, tc.want)
			}
		})
	}
}

func TestFSEnabledLinkNamesAcceptConfSuffixOnWindows(t *testing.T) {
	if got := fsEnabledLinkNames("app", "linux"); !reflect.DeepEqual(got, []string{"app"}) {
		t.Fatalf("linux enabled names = %#v", got)
	}
	if got := fsEnabledLinkNames("app", "windows"); !reflect.DeepEqual(got, []string{"app", "app.conf"}) {
		t.Fatalf("windows enabled names = %#v", got)
	}
	if got := fsEnabledLinkBaseNames("app", "linux"); !reflect.DeepEqual(got, []string{"app"}) {
		t.Fatalf("linux base names = %#v", got)
	}
	if got := fsEnabledLinkBaseNames("app", "windows"); !reflect.DeepEqual(got, []string{"app"}) {
		t.Fatalf("windows plain base names = %#v", got)
	}
	if got := fsEnabledLinkBaseNames("app.conf", "windows"); !reflect.DeepEqual(got, []string{"app.conf", "app"}) {
		t.Fatalf("windows .conf base names = %#v", got)
	}
	if got := fsEnabledLinkBaseNames("app.CONF", "windows"); !reflect.DeepEqual(got, []string{"app.CONF", "app"}) {
		t.Fatalf("windows uppercase .conf base names = %#v", got)
	}
	if got := fsEnabledLinkBaseNames(".conf", "windows"); !reflect.DeepEqual(got, []string{".conf"}) {
		t.Fatalf("windows bare .conf base names = %#v", got)
	}
	if got := fsEnabledLinkBaseNames("app.conf", "linux"); !reflect.DeepEqual(got, []string{"app.conf"}) {
		t.Fatalf("linux .conf base names = %#v", got)
	}
}

func TestFSModeMatchesSkipsPermissionsWhenNotCompared(t *testing.T) {
	if !fsModeMatches(0o644, 0o644, true) {
		t.Fatalf("equal modes must match")
	}
	if fsModeMatches(0o644, 0o600, true) {
		t.Fatalf("different modes must not match when compared")
	}
	if !fsModeMatches(0o666, 0o600, false) {
		t.Fatalf("modes must be ignored when not compared")
	}
	if !fsModeMatches(0o444, 0o644, false) {
		t.Fatalf("read-only mode must be ignored when not compared")
	}
}

func TestFSRetryRenameRetriesTransientFailures(t *testing.T) {
	transient := errors.New("sharing violation")
	calls := 0
	err := fsRetryRename(func() error {
		calls++
		if calls < 3 {
			return transient
		}
		return nil
	}, func(err error) bool { return errors.Is(err, transient) }, 5, 0)
	if err != nil {
		t.Fatalf("retry returned %v, want nil", err)
	}
	if calls != 3 {
		t.Fatalf("rename calls = %d, want 3", calls)
	}

	calls = 0
	err = fsRetryRename(func() error {
		calls++
		return transient
	}, func(err error) bool { return errors.Is(err, transient) }, 4, 0)
	if !errors.Is(err, transient) {
		t.Fatalf("exhausted retry returned %v", err)
	}
	if calls != 4 {
		t.Fatalf("exhausted rename calls = %d, want 4", calls)
	}

	permanent := errors.New("access denied permanently")
	calls = 0
	err = fsRetryRename(func() error {
		calls++
		return permanent
	}, func(err error) bool { return errors.Is(err, transient) }, 5, 0)
	if !errors.Is(err, permanent) {
		t.Fatalf("non-retryable returned %v", err)
	}
	if calls != 1 {
		t.Fatalf("non-retryable rename calls = %d, want 1", calls)
	}

	calls = 0
	err = fsRetryRename(func() error {
		calls++
		return nil
	}, func(error) bool { return true }, 3, time.Nanosecond)
	if err != nil || calls != 1 {
		t.Fatalf("immediate success: err=%v calls=%d", err, calls)
	}

	calls = 0
	err = fsRetryRename(func() error {
		calls++
		return transient
	}, func(err error) bool { return errors.Is(err, transient) }, 0, 0)
	if !errors.Is(err, transient) || calls != 1 {
		t.Fatalf("zero attempts must run once: err=%v calls=%d", err, calls)
	}
}
