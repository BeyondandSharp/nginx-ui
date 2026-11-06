package runtimecore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/nginxc"
)

type testCoreEnv struct {
	core     *Core
	confDir  string
	logDir   string
	fakeSbin string
	flags    string
}

func newTestCore(t *testing.T) *testCoreEnv {
	t.Helper()
	root := t.TempDir()
	confDir := filepath.Join(root, "nginx-conf")
	logDir := filepath.Join(root, "logs")
	dataDir := filepath.Join(root, "agent")
	flags := filepath.Join(root, "flags")
	for _, dir := range []string{
		confDir,
		filepath.Join(confDir, "conf.d"),
		filepath.Join(confDir, "sites-available"),
		filepath.Join(confDir, "sites-enabled"),
		filepath.Join(confDir, "streams-available"),
		filepath.Join(confDir, "streams-enabled"),
		filepath.Join(confDir, "ssl"),
		logDir,
		dataDir,
		flags,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(confDir, "nginx.conf"), []byte("events {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "access.log"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	script := filepath.Join(root, "nginx")
	content := `#!/bin/sh
echo "$@" >> "` + filepath.Join(root, "calls.log") + `"
case "$1" in
  -V)
    echo "nginx version: nginx/1.27.0"
    echo "configure arguments: --conf-path=` + filepath.Join(confDir, "nginx.conf") + ` --pid-path=` + filepath.Join(confDir, "nginx.pid") + ` --http-log-path=` + filepath.Join(logDir, "access.log") + ` --error-log-path=` + filepath.Join(logDir, "error.log") + `"
    exit 0
    ;;
  -t)
    if [ -f "` + filepath.Join(flags, "fail-test") + `" ]; then echo "nginx: configuration file test failed"; exit 1; fi
    exit 0
    ;;
  -s)
    if [ "$2" = "reload" ] && [ -f "` + filepath.Join(flags, "fail-reload") + `" ]; then echo "reload failed"; exit 1; fi
    exit 0
    ;;
esac
exit 0
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}

	core, err := New(Config{
		Nginx: nginxc.Config{
			SbinPath:            script,
			ConfigDir:           confDir,
			ConfigPath:          filepath.Join(confDir, "nginx.conf"),
			PIDPath:             filepath.Join(confDir, "nginx.pid"),
			AccessLogPath:       filepath.Join(logDir, "access.log"),
			ErrorLogPath:        filepath.Join(logDir, "error.log"),
			CommandTimeout:      10 * time.Second,
			RestartStrategy:     "signal",
			SitesAvailableDir:   filepath.Join(confDir, "sites-available"),
			SitesEnabledDir:     filepath.Join(confDir, "sites-enabled"),
			StreamsAvailableDir: filepath.Join(confDir, "streams-available"),
			StreamsEnabledDir:   filepath.Join(confDir, "streams-enabled"),
			CertDirs:            []string{filepath.Join(confDir, "ssl")},
			LogDirs:             []string{logDir},
		},
		DataDir:  dataDir,
		LogDirs:  []string{logDir},
		CertDirs: []string{filepath.Join(confDir, "ssl")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &testCoreEnv{core: core, confDir: confDir, logDir: logDir, fakeSbin: script, flags: flags}
}

func TestInfoAndStatus(t *testing.T) {
	env := newTestCore(t)
	info, err := env.core.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Nginx.Version != "1.27.0" {
		t.Fatalf("version = %q", info.Nginx.Version)
	}
	if info.Layout.ConfigDir != env.confDir {
		t.Fatalf("layout = %+v", info.Layout)
	}
	if len(info.Capabilities) != 0 {
		t.Fatalf("base capabilities should be empty, got %v", info.Capabilities)
	}

	status, err := env.core.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Nginx.Running {
		t.Fatal("nginx reported running without a pid file")
	}
	if status.System.MemoryTotal == "" {
		t.Fatal("memory total is empty")
	}
}

func TestTestAndApplyWrite(t *testing.T) {
	env := newTestCore(t)
	target := filepath.Join(env.confDir, "conf.d", "example.conf")
	request := &agentapi.ApplyRequest{
		Reason: "test",
		Ops: []agentapi.FileOp{
			{Type: agentapi.OpWrite, Path: target, Content: "server { listen 80; }", Mode: "0644"},
		},
		Nginx: agentapi.NginxApplyOptions{Test: true},
	}
	result, err := env.core.Apply(context.Background(), request)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(result.Applied) != 1 {
		t.Fatalf("applied = %+v", result.Applied)
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "server { listen 80; }" {
		t.Fatalf("content = %q, err = %v", content, err)
	}

	// The same content is a no-op and is reported as skipped.
	result, err = env.core.Apply(context.Background(), request)
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if len(result.Skipped) != 1 || len(result.Applied) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestApplyRejectsPathEscape(t *testing.T) {
	env := newTestCore(t)
	outside := filepath.Join(t.TempDir(), "outside.conf")
	_, err := env.core.Apply(context.Background(), &agentapi.ApplyRequest{
		Ops:   []agentapi.FileOp{{Type: agentapi.OpWrite, Path: outside, Content: "x"}},
		Nginx: agentapi.NginxApplyOptions{},
	})
	if err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(outside); !os.IsNotExist(statErr) {
		t.Fatal("outside file was written")
	}
}

func TestApplyRollsBackWhenTestFails(t *testing.T) {
	env := newTestCore(t)
	target := filepath.Join(env.confDir, "conf.d", "example.conf")
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.flags, "fail-test"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := env.core.Apply(context.Background(), &agentapi.ApplyRequest{
		Ops:   []agentapi.FileOp{{Type: agentapi.OpWrite, Path: target, Content: "new"}},
		Nginx: agentapi.NginxApplyOptions{Test: true},
	})
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("error = %v", err)
	}
	if result == nil || !result.RolledBack {
		t.Fatalf("result = %+v", result)
	}
	content, _ := os.ReadFile(target)
	if string(content) != "old" {
		t.Fatalf("content = %q, want old", content)
	}
}

func TestApplyRollsBackWhenReloadFails(t *testing.T) {
	env := newTestCore(t)
	target := filepath.Join(env.confDir, "conf.d", "example.conf")
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A live PID makes Reload take the `-s reload` path instead of starting.
	if err := os.WriteFile(filepath.Join(env.confDir, "nginx.pid"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.flags, "fail-reload"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := env.core.Apply(context.Background(), &agentapi.ApplyRequest{
		Ops:   []agentapi.FileOp{{Type: agentapi.OpWrite, Path: target, Content: "new"}},
		Nginx: agentapi.NginxApplyOptions{Test: true, Reload: true},
	})
	if err == nil {
		t.Fatal("reload failure not reported")
	}
	if result == nil || !result.RolledBack {
		t.Fatalf("result = %+v", result)
	}
	content, _ := os.ReadFile(target)
	if string(content) != "old" {
		t.Fatalf("content = %q, want old", content)
	}
}

func TestApplySymlinkAndRemove(t *testing.T) {
	env := newTestCore(t)
	available := filepath.Join(env.confDir, "sites-available", "example.com")
	enabled := filepath.Join(env.confDir, "sites-enabled", "example.com")
	if err := os.WriteFile(available, []byte("server {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := env.core.Apply(context.Background(), &agentapi.ApplyRequest{
		Ops: []agentapi.FileOp{
			{Type: agentapi.OpSymlink, Path: enabled, Target: available},
		},
		Nginx: agentapi.NginxApplyOptions{Test: true},
	})
	if err != nil {
		t.Fatalf("apply symlink: %v", err)
	}
	if target, err := os.Readlink(enabled); err != nil || target != available {
		t.Fatalf("link = %q, err = %v", target, err)
	}
	_, err = env.core.Apply(context.Background(), &agentapi.ApplyRequest{
		Ops:   []agentapi.FileOp{{Type: agentapi.OpRemove, Path: enabled, MissingOK: true}},
		Nginx: agentapi.NginxApplyOptions{Test: true},
	})
	if err != nil {
		t.Fatalf("apply remove: %v", err)
	}
	if _, err := os.Lstat(enabled); !os.IsNotExist(err) {
		t.Fatal("link still exists")
	}
}

func TestReadFileAndList(t *testing.T) {
	env := newTestCore(t)
	payload, err := env.core.ReadFile(context.Background(), filepath.Join(env.confDir, "nginx.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Encoding != "utf8" || !strings.Contains(payload.Content, "events") {
		t.Fatalf("payload = %+v", payload)
	}
	if _, err := env.core.ReadFile(context.Background(), filepath.Join(t.TempDir(), "x")); err == nil {
		t.Fatal("outside file read")
	}
	entries, err := env.core.ListFiles(context.Background(), filepath.Join(env.confDir, "sites-available"))
	if err != nil {
		t.Fatal(err)
	}
	_ = entries
}

func TestReadAndTailLogs(t *testing.T) {
	env := newTestCore(t)
	page, err := env.core.ReadLogs(context.Background(), filepath.Join(env.logDir, "access.log"), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Lines) != 2 || page.Lines[0] != "one" {
		t.Fatalf("page = %+v", page)
	}
	writer := &strings.Builder{}
	if err := env.core.TailLogs(context.Background(), filepath.Join(env.logDir, "access.log"), writer, false); err != nil {
		t.Fatalf("tail: %v", err)
	}
	if _, err := env.core.ReadLogs(context.Background(), filepath.Join(t.TempDir(), "x.log"), 0, 1); err == nil {
		t.Fatal("outside log read")
	}
}

func TestJournalPersists(t *testing.T) {
	env := newTestCore(t)
	target := filepath.Join(env.confDir, "conf.d", "example.conf")
	if _, err := env.core.Apply(context.Background(), &agentapi.ApplyRequest{
		Reason: "persist",
		Ops:    []agentapi.FileOp{{Type: agentapi.OpWrite, Path: target, Content: "x"}},
		Nginx:  agentapi.NginxApplyOptions{Test: true},
	}); err != nil {
		t.Fatal(err)
	}
	journal, err := env.core.Journal(context.Background())
	if err != nil || len(journal.Entries) != 1 {
		t.Fatalf("journal = %+v, err = %v", journal, err)
	}
	raw, err := os.ReadFile(filepath.Join(env.core.dataDir, journalFileName))
	if err != nil {
		t.Fatal(err)
	}
	var decoded agentapi.Journal
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded.Entries) != 1 {
		t.Fatalf("journal file = %s, err = %v", raw, err)
	}

	reopened, err := New(env.core.cfg)
	if err != nil {
		t.Fatal(err)
	}
	journal, _ = reopened.Journal(context.Background())
	if len(journal.Entries) != 1 || journal.Entries[0].Reason != "persist" {
		t.Fatalf("reloaded journal = %+v", journal)
	}
}
