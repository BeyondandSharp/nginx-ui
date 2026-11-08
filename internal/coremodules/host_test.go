package coremodules

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

func shellManifest(t *testing.T, name, version, entry string, script []byte, runtimeType string) agentapi.ModuleManifest {
	t.Helper()
	sum := sha256.Sum256(script)
	return agentapi.ModuleManifest{
		Name: name, Version: version, APIVersion: "action.v1",
		Entry: entry, SHA256: hex.EncodeToString(sum[:]), Runtime: runtimeType,
	}
}

func TestInstallInvokeDisable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s' \"$line\"\n")
	manifest := shellManifest(t, "demo", "1.0.0", "demo.sh", script, "")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	out, err := host.RunAction(context.Background(), "demo", "ping", map[string]any{"x": "y"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("empty module output")
	}
	if err := host.SetEnabled("demo", false); err != nil {
		t.Fatal(err)
	}
	if _, err := host.RunAction(context.Background(), "demo", "ping", nil); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("disabled module was invoked: %v", err)
	}
	if err := host.Disable("demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(host.Root() + "/demo"); !os.IsNotExist(err) {
		t.Fatal("module directory survived removal")
	}
}

func TestWorkerModuleReusesProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nwhile read line; do printf '%s\\n' \"$line\"; done\n")
	manifest := shellManifest(t, "worker", "1.0.0", "worker.sh", script, "worker")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	first, err := host.RunAction(context.Background(), "worker", "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := host.RunAction(context.Background(), "worker", "two", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), `"action":"one"`) || !strings.Contains(string(second), `"action":"two"`) {
		t.Fatalf("unexpected worker responses %q %q", first, second)
	}
}

func TestWorkerRestartsAfterExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s\\n' \"$line\"\nexit 0\n")
	manifest := shellManifest(t, "crash", "1.0.0", "crash.sh", script, "worker")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	if _, err := host.RunAction(context.Background(), "crash", "one", nil); err != nil {
		t.Fatal(err)
	}
	second, err := host.RunAction(context.Background(), "crash", "two", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(second), `"action":"two"`) {
		t.Fatalf("unexpected response %q", second)
	}
}

func TestSignatureVerifier(t *testing.T) {
	host, err := New(Config{
		Root: t.TempDir(),
		Verify: func(_ context.Context, manifest, signature []byte) error {
			if string(signature) != "good" {
				return errors.New("bad signature")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s' \"$line\"\n")
	raw, err := json.Marshal(shellManifest(t, "signed", "1.0.0", "signed.sh", script, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Install(context.Background(), raw, []byte("bad"), script); err == nil {
		t.Fatal("invalid signature accepted")
	}
	if _, err := host.Install(context.Background(), raw, []byte("good"), script); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackActivatesPreviousVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	first := []byte("#!/bin/sh\nread line\nprintf 'v1'\n")
	second := []byte("#!/bin/sh\nread line\nprintf 'v2'\n")
	if _, err := host.InstallArtifact(context.Background(), shellManifest(t, "roll", "1.0.0", "roll.sh", first, ""), first); err != nil {
		t.Fatal(err)
	}
	if _, err := host.InstallArtifact(context.Background(), shellManifest(t, "roll", "2.0.0", "roll.sh", second, ""), second); err != nil {
		t.Fatal(err)
	}
	state, err := host.Rollback("roll")
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != "1.0.0" {
		t.Fatalf("unexpected rollback version %q", state.Version)
	}
	out, err := host.RunAction(context.Background(), "roll", "ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "v1" {
		t.Fatalf("unexpected rollback output %q", out)
	}
}

func TestListIsSorted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s' \"$line\"\n")
	for _, name := range []string{"zeta", "alpha"} {
		manifest := shellManifest(t, name, "1.0.0", name+".sh", script, "")
		if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
			t.Fatal(err)
		}
	}
	states := host.List()
	if len(states) != 2 || states[0].Name != "alpha" || states[1].Name != "zeta" {
		t.Fatalf("unexpected list order %+v", states)
	}
	if states[0].Health != "healthy" {
		t.Fatalf("unexpected health %q", states[0].Health)
	}
}

func TestRunDuplex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nwhile read line; do printf 'out:%s\\n' \"$line\"; done\n")
	manifest := shellManifest(t, "duplex", "1.0.0", "duplex.sh", script, "duplex")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := host.RunDuplex(context.Background(), "duplex", strings.NewReader("a\nb\n"), &stdout); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "out:a\nout:b\n" {
		t.Fatalf("unexpected duplex output %q", stdout.String())
	}
}

func TestCollectUsesWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	root := t.TempDir()
	counter := filepath.Join(root, "starts")
	host, err := New(Config{Root: filepath.Join(root, "modules"), Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\necho start >> " + counter + "\nwhile read line; do printf '%s\\n' '{\"ok\":true,\"snapshot\":{\"nginx\":{\"running\":true}}}'; done\n")
	manifest := shellManifest(t, "collector", "1.0.0", "collector.sh", script, "worker")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	first, err := host.Collect(context.Background(), "collector", agentapi.ModuleCollectRequest{Name: "collector"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := host.Collect(context.Background(), "collector", agentapi.ModuleCollectRequest{Name: "collector"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first.Data), `"running":true`) || !strings.Contains(string(second.Data), `"running":true`) {
		t.Fatalf("unexpected snapshots %q %q", first.Data, second.Data)
	}
	raw, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "start") != 1 {
		t.Fatalf("worker was not reused: %q", string(raw))
	}
}

func TestModuleDataDirIsExported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	root := t.TempDir()
	host, err := New(Config{Root: filepath.Join(root, "modules"), DataRoot: filepath.Join(root, "module-data")})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s' \"$NGINX_UI_MODULE_DATA_DIR\"\n")
	manifest := shellManifest(t, "stateful", "1.0.0", "stateful.sh", script, "")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	out, err := host.RunAction(context.Background(), "stateful", "ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := string(out)
	if dataDir == "" {
		t.Fatal("module data directory is not exported")
	}
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Fatalf("module data directory is missing: %v", err)
	}
}

func TestModuleSettingsRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	root := t.TempDir()
	host, err := New(Config{Root: filepath.Join(root, "modules"), DataRoot: filepath.Join(root, "module-data")})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s' \"$NGINX_UI_SETTING_RESOLVER\"\n")
	manifest := shellManifest(t, "settings", "1.0.0", "settings.sh", script, "")
	manifest.Settings = []agentapi.ModuleSetting{
		{Key: "resolver", Title: "DNS resolver", Type: "string", Default: "1.1.1.1"},
		{Key: "retries", Title: "Retries", Type: "int", Default: "3"},
		{Key: "mode", Title: "Mode", Type: "select", Default: "fast", Options: []string{"fast", "safe"}},
	}
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}

	schema, values, ok := host.ModuleSettings("settings")
	if !ok || len(schema) != 3 || values["resolver"] != "1.1.1.1" || values["retries"] != "3" || values["mode"] != "fast" {
		t.Fatalf("unexpected defaults schema=%v values=%v ok=%v", schema, values, ok)
	}
	out, err := host.RunAction(context.Background(), "settings", "ping", nil)
	if err != nil || string(out) != "1.1.1.1" {
		t.Fatalf("default settings not exported: %q err=%v", out, err)
	}

	if err := host.SetModuleSettings("settings", map[string]string{"resolver": "9.9.9.9", "retries": "5", "mode": "safe"}); err != nil {
		t.Fatal(err)
	}
	out, err = host.RunAction(context.Background(), "settings", "ping", nil)
	if err != nil || string(out) != "9.9.9.9" {
		t.Fatalf("updated settings not exported: %q err=%v", out, err)
	}
	if err := host.SetModuleSettings("settings", map[string]string{"retries": "many"}); err == nil {
		t.Fatal("invalid integer accepted")
	}
	if err := host.SetModuleSettings("settings", map[string]string{"mode": "turbo"}); err == nil {
		t.Fatal("invalid select value accepted")
	}
	if err := host.SetModuleSettings("settings", map[string]string{"unknown": "x"}); err == nil {
		t.Fatal("unknown setting accepted")
	}

	reopened, err := New(Config{Root: filepath.Join(root, "modules"), DataRoot: filepath.Join(root, "module-data")})
	if err != nil {
		t.Fatal(err)
	}
	_, persisted, ok := reopened.ModuleSettings("settings")
	if !ok || persisted["resolver"] != "9.9.9.9" || persisted["retries"] != "5" {
		t.Fatalf("settings were not persisted: %v", persisted)
	}
}

func TestSettingEnvKey(t *testing.T) {
	cases := map[string]string{
		"resolver":      "NGINX_UI_SETTING_RESOLVER",
		"scan-timeout":  "NGINX_UI_SETTING_SCAN_TIMEOUT",
		"max_retry.num": "NGINX_UI_SETTING_MAX_RETRY_NUM",
	}
	for key, want := range cases {
		if got := settingEnvKey(key); got != want {
			t.Fatalf("settingEnvKey(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestValidateManifest(t *testing.T) {
	base := agentapi.ModuleManifest{
		Name: "demo", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "demo", SHA256: strings.Repeat("a", 64),
	}
	if err := validateManifest(base); err != nil {
		t.Fatalf("base manifest rejected: %v", err)
	}
	valid := base
	valid.Permissions = []string{"http", "secrets"}
	valid.Routes = []agentapi.ModuleRoute{{Method: "get", Path: "demo/status"}}
	valid.LegacyRoutes = []agentapi.ModuleLegacyRoute{{Prefix: "/api/demo"}}
	valid.Menu = []agentapi.ModuleMenu{{Path: "/demo", Title: "Demo"}}
	valid.Dependencies = []string{"nginx-control"}
	valid.Env = map[string]string{"DEMO": "1"}
	valid.Settings = []agentapi.ModuleSetting{
		{Key: "resolver", Title: "Resolver", Type: "string"},
		{Key: "retries", Title: "Retries", Type: "int", Default: "3"},
		{Key: "enabled", Title: "Enabled", Type: "bool", Default: "true"},
		{Key: "mode", Title: "Mode", Type: "select", Default: "fast", Options: []string{"fast", "safe"}},
	}
	if err := validateManifest(valid); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	cases := map[string]func(*agentapi.ModuleManifest){
		"unknown permission":     func(m *agentapi.ModuleManifest) { m.Permissions = []string{"fs"} },
		"bad checksum":           func(m *agentapi.ModuleManifest) { m.SHA256 = strings.Repeat("z", 64) },
		"bad route method":       func(m *agentapi.ModuleManifest) { m.Routes = []agentapi.ModuleRoute{{Method: "FETCH", Path: "x"}} },
		"empty route path":       func(m *agentapi.ModuleManifest) { m.Routes = []agentapi.ModuleRoute{{Method: "GET"}} },
		"relative legacy prefix": func(m *agentapi.ModuleManifest) { m.LegacyRoutes = []agentapi.ModuleLegacyRoute{{Prefix: "api/demo"}} },
		"menu without title":     func(m *agentapi.ModuleManifest) { m.Menu = []agentapi.ModuleMenu{{Path: "/demo"}} },
		"self dependency":        func(m *agentapi.ModuleManifest) { m.Dependencies = []string{"demo"} },
		"invalid dependency":     func(m *agentapi.ModuleManifest) { m.Dependencies = []string{"Bad Name"} },
		"env key with equals":    func(m *agentapi.ModuleManifest) { m.Env = map[string]string{"A=B": "1"} },
		"duplicate setting": func(m *agentapi.ModuleManifest) {
			m.Settings = []agentapi.ModuleSetting{{Key: "a", Type: "string"}, {Key: "a", Type: "string"}}
		},
		"unsupported setting":    func(m *agentapi.ModuleManifest) { m.Settings = []agentapi.ModuleSetting{{Key: "a", Type: "float"}} },
		"select without options": func(m *agentapi.ModuleManifest) { m.Settings = []agentapi.ModuleSetting{{Key: "a", Type: "select"}} },
		"select bad default": func(m *agentapi.ModuleManifest) {
			m.Settings = []agentapi.ModuleSetting{{Key: "a", Type: "select", Default: "x", Options: []string{"y"}}}
		},
		"bad boolean default": func(m *agentapi.ModuleManifest) {
			m.Settings = []agentapi.ModuleSetting{{Key: "a", Type: "bool", Default: "yes"}}
		},
		"bad integer default": func(m *agentapi.ModuleManifest) {
			m.Settings = []agentapi.ModuleSetting{{Key: "a", Type: "int", Default: "many"}}
		},
		"invalid setting key": func(m *agentapi.ModuleManifest) {
			m.Settings = []agentapi.ModuleSetting{{Key: "Bad Key", Type: "string"}}
		},
	}
	for name, mutate := range cases {
		manifest := base
		mutate(&manifest)
		if err := validateManifest(manifest); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestValidateManifestStoreCapabilities(t *testing.T) {
	base := agentapi.ModuleManifest{
		Name: "demo", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "demo", SHA256: strings.Repeat("a", 64),
	}
	valid := []struct {
		name   string
		mutate func(*agentapi.ModuleManifest)
	}{
		{"consumer", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"http", "database"}
			m.Capabilities = []string{"store:notify/notifications"}
		}},
		{"provider", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"http", "database"}
			m.Provides = []string{"store:cert-store/certificates"}
		}},
		{"wildcard permission", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"*"}
			m.Capabilities = []string{"store:notify/channels"}
		}},
		{"domain and store capabilities", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"http", "database"}
			m.Capabilities = []string{"files", "store:metrics/analytic"}
			m.Provides = []string{"store:metrics/collector"}
		}},
	}
	for _, test := range valid {
		t.Run("valid/"+test.name, func(t *testing.T) {
			manifest := base
			test.mutate(&manifest)
			if err := validateManifest(manifest); err != nil {
				t.Fatalf("%s rejected: %v", test.name, err)
			}
		})
	}

	invalid := []struct {
		name   string
		mutate func(*agentapi.ModuleManifest)
		want   string
	}{
		{"consumer without database", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"http"}
			m.Capabilities = []string{"store:notify/notifications"}
		}, `store collection "notify/notifications" requires the database permission`},
		{"provider without database", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"http"}
			m.Provides = []string{"store:cert-store/certificates"}
		}, `store collection "cert-store/certificates" requires the database permission`},
		{"missing collection name", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"database"}
			m.Capabilities = []string{"store:notify"}
		}, "invalid store capability"},
		{"missing owner", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"database"}
			m.Capabilities = []string{"store:/notifications"}
		}, "invalid store capability"},
		{"uppercase owner", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"database"}
			m.Capabilities = []string{"store:Notify/notifications"}
		}, "invalid store capability"},
		{"extra path segment", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"database"}
			m.Capabilities = []string{"store:notify/notifications/extra"}
		}, "invalid store capability"},
		{"duplicate store capability", func(m *agentapi.ModuleManifest) {
			m.Permissions = []string{"database"}
			m.Provides = []string{"store:notify/notifications"}
			m.Capabilities = []string{"store:notify/notifications"}
		}, "duplicate capability"},
	}
	for _, test := range invalid {
		t.Run("invalid/"+test.name, func(t *testing.T) {
			manifest := base
			test.mutate(&manifest)
			err := validateManifest(manifest)
			if err == nil {
				t.Fatalf("%s was accepted", test.name)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("%s returned %q, want it to contain %q", test.name, err.Error(), test.want)
			}
		})
	}
}

func TestPurgeDataRemovesOnlyModuleData(t *testing.T) {
	root := t.TempDir()
	host, err := New(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "data", "demo")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(root, "state.json")
	if err := os.WriteFile(statePath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "cache.db"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := host.PurgeData("demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatal("module data directory survived purge")
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatal("purge removed host state")
	}
	if err := host.PurgeData("../demo"); err == nil {
		t.Fatal("invalid module name was accepted")
	}
}

func TestRunActionStreamRelaysChunks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\n" +
		"printf '{\"stream\":true,\"status\":201,\"content_type\":\"text/event-stream\",\"headers\":{\"Cache-Control\":\"no-cache\"}}\\n'\n" +
		"printf 'event:message\\ndata:first\\n\\n'\n" +
		"printf 'event:message\\ndata:second\\n\\n'\n")
	manifest := shellManifest(t, "streamer", "1.0.0", "streamer.sh", script, "")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	var start agentapi.ModuleStreamStart
	var chunks bytes.Buffer
	buffered, err := host.RunActionStream(context.Background(), "streamer", "http_stream", nil,
		func(value agentapi.ModuleStreamStart) error {
			start = value
			return nil
		},
		func(chunk []byte) error {
			_, writeErr := chunks.Write(chunk)
			return writeErr
		})
	if err != nil {
		t.Fatal(err)
	}
	if buffered != nil {
		t.Fatalf("stream returned a buffered answer: %s", buffered)
	}
	if !start.Stream || start.Status != http.StatusCreated ||
		start.ContentType != "text/event-stream" || start.Headers["Cache-Control"] != "no-cache" {
		t.Fatalf("unexpected start line: %+v", start)
	}
	if !strings.Contains(chunks.String(), "data:first") || !strings.Contains(chunks.String(), "data:second") {
		t.Fatalf("chunks were not relayed: %q", chunks.String())
	}
}

func TestRunActionStreamBufferedAnswer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\n" +
		"printf '{\"status\":406,\"content_type\":\"application/json; charset=utf-8\",\"body\":\"{\\\\\"message\\\\\":\\\\\"bad\\\\\"}\"}\\n'\n")
	manifest := shellManifest(t, "answer", "1.0.0", "answer.sh", script, "")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	called := false
	buffered, err := host.RunActionStream(context.Background(), "answer", "http_stream", nil,
		func(agentapi.ModuleStreamStart) error {
			called = true
			return nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("a buffered answer must not start a stream")
	}
	var envelope struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(buffered, &envelope); err != nil {
		t.Fatalf("decode buffered answer: %v", err)
	}
	if envelope.Status != http.StatusNotAcceptable {
		t.Fatalf("unexpected status %d", envelope.Status)
	}
}

func TestRunActionStreamCancelsTheChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	// The child stays alive until it is killed; the stream must return the
	// context error as soon as the caller cancels.
	script := []byte("#!/bin/sh\nread line\n" +
		"printf '{\"stream\":true,\"status\":200,\"content_type\":\"text/event-stream\"}\\n'\n" +
		"while true; do sleep 1; done\n")
	manifest := shellManifest(t, "cancellable", "1.0.0", "cancellable.sh", script, "")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err = host.RunActionStream(ctx, "cancellable", "http_stream", nil,
		func(agentapi.ModuleStreamStart) error {
			cancel()
			return nil
		}, func([]byte) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestRunActionStreamStartErrorAborts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\n" +
		"printf '{\"stream\":true,\"status\":200,\"content_type\":\"text/event-stream\"}\\n'\n" +
		"while true; do sleep 1; done\n")
	manifest := shellManifest(t, "abort", "1.0.0", "abort.sh", script, "")
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	expected := errors.New("stop")
	_, err = host.RunActionStream(context.Background(), "abort", "http_stream", nil,
		func(agentapi.ModuleStreamStart) error { return expected },
		func([]byte) error { return nil })
	if !errors.Is(err, expected) {
		t.Fatalf("expected the start error, got %v", err)
	}
}
