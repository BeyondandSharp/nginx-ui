package main

import (
	"context"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestParseNginxConfigureArguments(t *testing.T) {
	t.Run("linux output", func(t *testing.T) {
		output := `nginx version: nginx/1.25.3
configure arguments: --prefix=/usr/local/nginx --conf-path=/etc/nginx/nginx.conf --http-log-path=/var/log/nginx/access.log --error-log-path=/var/log/nginx/error.log --with-http_ssl_module
`
		got := parseNginxConfigureArguments(output)
		want := map[string]string{
			"prefix":         "/usr/local/nginx",
			"conf-path":      "/etc/nginx/nginx.conf",
			"http-log-path":  "/var/log/nginx/access.log",
			"error-log-path": "/var/log/nginx/error.log",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("parse = %#v, want %#v", got, want)
		}
	})

	t.Run("official windows build with relative paths", func(t *testing.T) {
		output := `nginx version: nginx/1.29.7
built by cl 19.44.35217 for x86
configure arguments: --with-cc=cl --builddir=objs.msvc8 --with-debug --prefix= --conf-path=conf/nginx.conf --pid-path=logs/nginx.pid --http-log-path=logs/access.log --error-log-path=logs/error.log --sbin-path=nginx.exe --http-client-body-temp-path=
`
		got := parseNginxConfigureArguments(output)
		want := map[string]string{
			"with-cc":                    "cl",
			"builddir":                   "objs.msvc8",
			"prefix":                     "",
			"conf-path":                  "conf/nginx.conf",
			"pid-path":                   "logs/nginx.pid",
			"http-log-path":              "logs/access.log",
			"error-log-path":             "logs/error.log",
			"sbin-path":                  "nginx.exe",
			"http-client-body-temp-path": "",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("parse = %#v, want %#v", got, want)
		}
	})

	t.Run("quoted paths with spaces", func(t *testing.T) {
		output := `configure arguments: --prefix="/Program Files/Nginx" --conf-path='/Program Files/Nginx/conf/nginx.conf' --with-cc-opt=-O2`
		got := parseNginxConfigureArguments(output)
		want := map[string]string{
			"prefix":      "/Program Files/Nginx",
			"conf-path":   "/Program Files/Nginx/conf/nginx.conf",
			"with-cc-opt": "-O2",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("parse = %#v, want %#v", got, want)
		}
	})

	t.Run("quoted value containing dashes", func(t *testing.T) {
		got := parseNginxConfigureArguments(`--prefix="C:\my -- nginx" --conf-path=conf/nginx.conf`)
		if got["prefix"] != `C:\my -- nginx` || got["conf-path"] != "conf/nginx.conf" {
			t.Fatalf("parse = %#v", got)
		}
	})

	t.Run("empty output", func(t *testing.T) {
		if got := parseNginxConfigureArguments(""); len(got) != 0 {
			t.Fatalf("parse = %#v, want empty", got)
		}
	})
}

func TestResolveNginxPathFor(t *testing.T) {
	cases := []struct {
		name, goos, prefix, path, want string
	}{
		{"windows relative conf", "windows", `C:\nginx`, "conf/nginx.conf", `C:\nginx\conf\nginx.conf`},
		{"windows relative pid", "windows", `C:\nginx`, "logs/nginx.pid", `C:\nginx\logs\nginx.pid`},
		{"windows forward slash prefix", "windows", "C:/nginx", "logs/nginx.pid", `C:\nginx\logs\nginx.pid`},
		{"windows trailing separator", "windows", `C:\nginx\`, "conf/nginx.conf", `C:\nginx\conf\nginx.conf`},
		{"windows cleans relative path", "windows", `C:\nginx`, "logs/../logs/nginx.pid", `C:\nginx\logs\nginx.pid`},
		{"windows absolute untouched", "windows", `D:\other`, `C:/nginx/conf/nginx.conf`, `C:/nginx/conf/nginx.conf`},
		{"windows UNC untouched", "windows", `C:\nginx`, `\\server\share\nginx\conf\nginx.conf`, `\\server\share\nginx\conf\nginx.conf`},
		{"windows empty prefix keeps relative", "windows", "", "conf/nginx.conf", "conf/nginx.conf"},
		{"windows empty path", "windows", `C:\nginx`, "", ""},
		{"linux leaves relative", "linux", "/usr/local/nginx", "conf/nginx.conf", "conf/nginx.conf"},
		{"linux leaves absolute", "linux", "/usr/local/nginx", "/etc/nginx/nginx.conf", "/etc/nginx/nginx.conf"},
		{"linux empty path", "linux", "/usr/local/nginx", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveNginxPathFor(tc.goos, tc.prefix, tc.path); got != tc.want {
				t.Fatalf("resolveNginxPathFor(%q, %q, %q) = %q, want %q", tc.goos, tc.prefix, tc.path, got, tc.want)
			}
		})
	}
}

func TestNginxPrefixFor(t *testing.T) {
	cases := []struct {
		name, goos, configured, exeDir, hinted, want string
	}{
		{"windows falls back to exe dir", "windows", "", `C:\nginx`, "", `C:\nginx`},
		{"windows configured prefix wins", "windows", `D:\prefix`, `C:\nginx`, `E:\hint`, `D:\prefix`},
		{"windows relative configured prefix resolves against exe dir", "windows", "inst", `C:\nginx`, "", `C:\nginx\inst`},
		{"windows exe dir wins over hint", "windows", "", `C:\nginx`, `D:\data`, `C:\nginx`},
		{"windows relative exe dir uses hint", "windows", "", ".", `D:\data`, `D:\data`},
		{"windows empty exe dir uses hint", "windows", "", "", `D:\data`, `D:\data`},
		{"windows nothing configured", "windows", "", "", "", ""},
		{"linux configured prefix", "linux", "/usr/local/nginx", "/usr/sbin", `D:\ignored`, "/usr/local/nginx"},
		{"linux exe dir", "linux", "", "/usr/sbin", "", "/usr/sbin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nginxPrefixFor(tc.goos, tc.configured, tc.exeDir, tc.hinted); got != tc.want {
				t.Fatalf("nginxPrefixFor(%q, %q, %q, %q) = %q, want %q", tc.goos, tc.configured, tc.exeDir, tc.hinted, got, tc.want)
			}
		})
	}
}

func TestConfiguredNginxPrefix(t *testing.T) {
	cases := []struct {
		configDir, want string
	}{
		{`C:\nginx\conf`, `C:\nginx`},
		{`C:/nginx/conf/`, `C:\nginx`},
		{`C:\nginx`, ""},
		{`D:\configs`, ""},
		{"", ""},
		{"conf", ""},
	}
	for _, tc := range cases {
		if got := configuredNginxPrefix(tc.configDir); got != tc.want {
			t.Fatalf("configuredNginxPrefix(%q) = %q, want %q", tc.configDir, got, tc.want)
		}
	}
}

func TestNginxConfDirFor(t *testing.T) {
	cases := []struct {
		name, goos, confPath, prefix, want string
	}{
		{"windows relative conf-path", "windows", "conf/nginx.conf", `C:\nginx`, `C:\nginx\conf`},
		{"windows absolute conf-path", "windows", `D:\cfg\nginx.conf`, `C:\nginx`, `D:\cfg`},
		{"windows default without conf-path", "windows", "", `C:\nginx`, `C:\nginx\conf`},
		{"windows default without prefix", "windows", "", "", "."},
		{"linux conf-path", "linux", "/etc/nginx/nginx.conf", "", "/etc/nginx"},
		{"linux default", "linux", "", "", "/etc/nginx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nginxConfDirFor(tc.goos, tc.confPath, tc.prefix); got != tc.want {
				t.Fatalf("nginxConfDirFor(%q, %q, %q) = %q, want %q", tc.goos, tc.confPath, tc.prefix, got, tc.want)
			}
		})
	}
}

func TestNginxConfEntryFor(t *testing.T) {
	cases := []struct {
		name, goos, confPath, prefix, confDir, want string
	}{
		{"windows relative conf-path", "windows", "conf/nginx.conf", `C:\nginx`, `C:\nginx\conf`, `C:\nginx\conf\nginx.conf`},
		{"windows config dir override", "windows", "conf/nginx.conf", `C:\nginx`, `D:\custom`, `D:\custom\nginx.conf`},
		{"windows absolute conf-path with config dir", "windows", `C:\nginx\conf\nginx.conf`, `C:\nginx`, `D:\custom`, `D:\custom\nginx.conf`},
		{"windows fallback name", "windows", "", `C:\nginx`, `C:\nginx\conf`, `C:\nginx\conf\nginx.conf`},
		{"linux conf-path", "linux", "/etc/nginx/nginx.conf", "", "/etc/nginx", "/etc/nginx/nginx.conf"},
		{"linux fallback name", "linux", "", "", "/etc/nginx", filepath.Join("/etc/nginx", "nginx.conf")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nginxConfEntryFor(tc.goos, tc.confPath, tc.prefix, tc.confDir); got != tc.want {
				t.Fatalf("nginxConfEntryFor(%q, %q, %q, %q) = %q, want %q", tc.goos, tc.confPath, tc.prefix, tc.confDir, got, tc.want)
			}
		})
	}
}

func TestNginxPIDPathFor(t *testing.T) {
	t.Run("windows resolves relative pid-path", func(t *testing.T) {
		called := false
		got := nginxPIDPathFor("windows", "logs/nginx.pid", `C:\nginx`, func(string) bool {
			called = true
			return true
		})
		if got != `C:\nginx\logs\nginx.pid` {
			t.Fatalf("pid path = %q", got)
		}
		if called {
			t.Fatal("windows must not probe Unix PID candidates")
		}
	})

	t.Run("windows without pid-path returns empty", func(t *testing.T) {
		called := false
		got := nginxPIDPathFor("windows", "", `C:\nginx`, func(string) bool {
			called = true
			return true
		})
		if got != "" || called {
			t.Fatalf("pid path = %q, candidates probed = %v", got, called)
		}
	})

	t.Run("linux probes candidates in order", func(t *testing.T) {
		var probed []string
		got := nginxPIDPathFor("linux", "", "", func(candidate string) bool {
			probed = append(probed, candidate)
			return candidate == "/run/nginx.pid"
		})
		if got != "/run/nginx.pid" {
			t.Fatalf("pid path = %q", got)
		}
		want := []string{"/var/run/nginx.pid", "/run/nginx.pid"}
		if !reflect.DeepEqual(probed, want) {
			t.Fatalf("probed = %v, want %v", probed, want)
		}
	})

	t.Run("linux keeps configured pid-path unchanged", func(t *testing.T) {
		got := nginxPIDPathFor("linux", "/opt/nginx/run/nginx.pid", "/usr/local/nginx", func(string) bool {
			return true
		})
		if got != "/opt/nginx/run/nginx.pid" {
			t.Fatalf("pid path = %q", got)
		}
	})

	t.Run("linux without pid-path or candidates", func(t *testing.T) {
		if got := nginxPIDPathFor("linux", "", "", func(string) bool { return false }); got != "" {
			t.Fatalf("pid path = %q, want empty", got)
		}
	})
}

func TestNginxBinaryFallbackCandidates(t *testing.T) {
	cases := []struct {
		name, goos, configDir string
		want                  []string
	}{
		{"windows prefix from config dir", "windows", `C:\nginx\conf`, []string{`C:\nginx\nginx.exe`}},
		{"windows forward slash config dir", "windows", "C:/nginx/conf/", []string{`C:\nginx\nginx.exe`}},
		{"windows non-standard config dir", "windows", `D:\configs`, nil},
		{"windows empty config dir", "windows", "", nil},
		{"linux has no fallback", "linux", "/etc/nginx", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := nginxBinaryFallbackCandidates(tc.goos, tc.configDir)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("candidates = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestNginxModulesPathCandidates(t *testing.T) {
	cases := []struct {
		name, goos, modulesPath, prefix string
		want                            []string
	}{
		{"windows default", "windows", "", `C:\nginx`, []string{`C:\nginx\modules`}},
		{"windows relative modules-path", "windows", "lib/modules", `C:\nginx`, []string{`C:\nginx\lib\modules`, `C:\nginx\modules`}},
		{"windows default modules-path", "windows", "modules", `C:\nginx`, []string{`C:\nginx\modules`, `C:\nginx\modules`}},
		{"windows absolute modules-path", "windows", `D:\mods`, `C:\nginx`, []string{`D:\mods`, `C:\nginx\modules`}},
		{"windows without prefix", "windows", "modules", "", []string{"modules"}},
		{"linux default", "linux", "", "", []string{"/usr/lib/nginx/modules"}},
		{"linux modules-path", "linux", "/opt/modules", "", []string{"/opt/modules", "/usr/lib/nginx/modules"}},
		{"linux relative modules-path stays relative", "linux", "modules", "", []string{"modules", "/usr/lib/nginx/modules"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := nginxModulesPathCandidates(tc.goos, tc.modulesPath, tc.prefix)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("candidates = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestParseServiceCommand(t *testing.T) {
	valid := []struct {
		name string
		args []string
		want serviceCommand
	}{
		{"install separate config", []string{"install", "--config", `C:\data\app.ini`}, serviceCommand{Action: "install", ConfigPath: `C:\data\app.ini`}},
		{"install equals config", []string{"install", "--config=C:\\data\\app.ini"}, serviceCommand{Action: "install", ConfigPath: `C:\data\app.ini`}},
		{"install single dash config", []string{"install", "-config", "app.ini"}, serviceCommand{Action: "install", ConfigPath: "app.ini"}},
		{"install single dash equals", []string{"install", "-config=app.ini"}, serviceCommand{Action: "install", ConfigPath: "app.ini"}},
		{"uninstall", []string{"uninstall"}, serviceCommand{Action: "uninstall"}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseServiceCommand(tc.args)
			if err != nil {
				t.Fatalf("parseServiceCommand(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Fatalf("parseServiceCommand(%v) = %#v, want %#v", tc.args, got, tc.want)
			}
		})
	}

	invalid := [][]string{
		nil,
		{"install"},
		{"install", "--config"},
		{"install", "--config", ""},
		{"install", "--config="},
		{"install", "--config", "a", "--config", "b"},
		{"install", "--config", "a", "extra"},
		{"install", "--unknown", "value"},
		{"uninstall", "--config", "app.ini"},
		{"restart"},
	}
	for _, args := range invalid {
		if _, err := parseServiceCommand(args); err == nil {
			t.Fatalf("parseServiceCommand(%v) succeeded, want error", args)
		}
	}
}

func TestWindowsServiceCommandConstruction(t *testing.T) {
	if got, want := windowsServiceArgs(`C:\data\app.ini`), []string{"--config", `C:\data\app.ini`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("windowsServiceArgs = %#v, want %#v", got, want)
	}
	if got, want := taskkillArgs(4321), []string{"/PID", "4321", "/T", "/F"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("taskkillArgs = %#v, want %#v", got, want)
	}
}

func TestServiceLogPath(t *testing.T) {
	dir := filepath.Join("data", "agent")
	want := filepath.Join(dir, "nginx-ui-agent.log")
	if got := serviceLogPath(dir); got != want {
		t.Fatalf("serviceLogPath(%q) = %q, want %q", dir, got, want)
	}
}

func TestShellCommandContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell command; Windows runs cmd.exe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := shellCommandContext(ctx, "printf ok").Output()
	if err != nil {
		t.Fatalf("shellCommandContext: %v", err)
	}
	if string(out) != "ok" {
		t.Fatalf("output = %q, want ok", out)
	}
}
