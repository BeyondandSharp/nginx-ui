package main

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadConfigLogDirWhiteList(t *testing.T) {
	confPath := filepath.Join(t.TempDir(), "app.ini")
	writeTestFile(t, confPath, `[nginx]
LogDirWhiteList = /var/log/nginx, /data/logs ,, /srv/log
AccessLogPath = /var/log/nginx/access.log

[node]
Name = test-router
`, 0o600)

	cfg, err := loadConfig(confPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	want := []string{"/var/log/nginx", "/data/logs", "/srv/log"}
	if !reflect.DeepEqual(cfg.NginxLogDirWhiteList, want) {
		t.Fatalf("LogDirWhiteList = %#v, want %#v", cfg.NginxLogDirWhiteList, want)
	}

	emptyPath := filepath.Join(t.TempDir(), "app.ini")
	writeTestFile(t, emptyPath, "[nginx]\nAccessLogPath = /var/log/nginx/access.log\n", 0o600)
	emptyCfg, err := loadConfig(emptyPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if len(emptyCfg.NginxLogDirWhiteList) != 0 {
		t.Fatalf("LogDirWhiteList = %#v, want empty", emptyCfg.NginxLogDirWhiteList)
	}
}

func TestParseIniList(t *testing.T) {
	cases := []struct {
		value string
		want  []string
	}{
		{"", nil},
		{"   ", nil},
		{",,,", nil},
		{"/a", []string{"/a"}},
		{"/a,/b", []string{"/a", "/b"}},
		{" /a , /b ,, /c ", []string{"/a", "/b", "/c"}},
	}
	for _, tc := range cases {
		if got := parseIniList(tc.value); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("parseIniList(%q) = %#v, want %#v", tc.value, got, tc.want)
		}
	}
}
