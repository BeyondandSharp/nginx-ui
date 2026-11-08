package nodeexec

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agent"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore"
	rconfig "github.com/0xJacky/Nginx-UI/internal/runtimecore/config"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/nginxc"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// TestAgentAppliesSiteWithoutInstalledModules exercises the real runtime core
// with an empty module directory: the controller must apply file operations and
// run nginx through the core primitives alone.
func TestAgentAppliesSiteWithoutInstalledModules(t *testing.T) {
	originalInstanceID := settings.NodeSettings.InstanceID
	originalCryptoSecret := settings.CryptoSettings.Secret
	t.Cleanup(func() {
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.CryptoSettings.Secret = originalCryptoSecret
		model.Use(nil)
	})
	settings.NodeSettings.InstanceID = "22222222-2222-4222-8222-222222222222"
	settings.CryptoSettings.Secret = "shell-only-root"

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(&model.Node{}, &model.NodeCredential{}); err != nil {
		t.Fatal(err)
	}
	model.Use(database)

	root := t.TempDir()
	confDir := filepath.Join(root, "nginx")
	logDir := filepath.Join(root, "logs")
	for _, dir := range []string{
		filepath.Join(confDir, "conf.d"),
		filepath.Join(confDir, "sites-available"),
		filepath.Join(confDir, "sites-enabled"),
		filepath.Join(confDir, "streams-available"),
		filepath.Join(confDir, "streams-enabled"),
		filepath.Join(confDir, "ssl"),
		logDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(confDir, "nginx.conf"), []byte("events {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	callsPath := filepath.Join(root, "calls.log")
	script := filepath.Join(root, "nginx-bin")
	scriptContent := `#!/bin/sh
echo "$@" >> "` + callsPath + `"
case "$1" in
  -V)
    echo "nginx version: nginx/1.27.0"
    echo "configure arguments: --conf-path=` + filepath.Join(confDir, "nginx.conf") + ` --pid-path=` + filepath.Join(confDir, "nginx.pid") + ` --http-log-path=` + filepath.Join(logDir, "access.log") + ` --error-log-path=` + filepath.Join(logDir, "error.log") + `"
    exit 0
    ;;
esac
exit 0
`
	if err := os.WriteFile(script, []byte(scriptContent), 0o755); err != nil {
		t.Fatal(err)
	}

	core, err := runtimecore.New(runtimecore.Config{
		DataDir:  filepath.Join(root, "agent-data"),
		LogDirs:  []string{logDir},
		CertDirs: []string{filepath.Join(confDir, "ssl")},
		Nginx: nginxc.Config{
			SbinPath:            script,
			ConfigDir:           confDir,
			ConfigPath:          filepath.Join(confDir, "nginx.conf"),
			PIDPath:             filepath.Join(confDir, "nginx.pid"),
			AccessLogPath:       filepath.Join(logDir, "access.log"),
			ErrorLogPath:        filepath.Join(logDir, "error.log"),
			CommandTimeout:      10 * time.Second,
			SitesAvailableDir:   filepath.Join(confDir, "sites-available"),
			SitesEnabledDir:     filepath.Join(confDir, "sites-enabled"),
			StreamsAvailableDir: filepath.Join(confDir, "streams-available"),
			StreamsEnabledDir:   filepath.Join(confDir, "streams-enabled"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })

	agentData := filepath.Join(root, "agent")
	store, err := agent.OpenStore(agentData, "")
	if err != nil {
		t.Fatal(err)
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	paired, err := store.Pair(context.Background(), settings.NodeSettings.InstanceID, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	serverCfg := &rconfig.Config{
		Server: rconfig.Server{Host: "127.0.0.1", Port: 9001},
		Node:   rconfig.Node{DataDir: agentData, BootstrapSecret: "bootstrap"},
		Agent:  rconfig.Agent{MaxBodyBytes: 16 << 20},
	}
	agentServer, err := agent.New(serverCfg, core, store, "no-modules", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(agentServer.Handler())
	t.Cleanup(server.Close)

	node := &model.Node{
		Name: "no-modules", URL: server.URL, Kind: model.NodeKindRuntime,
		AuthMethod: model.NodeAuthMethodPaired, CredentialStatus: model.NodeCredentialStatusActive,
		Enabled: true,
	}
	if err := database.Create(node).Error; err != nil {
		t.Fatal(err)
	}
	encryptedPrivate, err := nodeauth.EncryptPrivateCredential(nodeauth.SigningCredentialPurpose(paired.CredentialID), privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&model.NodeCredential{
		NodeID: node.ID, CredentialID: paired.CredentialID, TargetInstanceID: paired.TargetInstanceID,
		PublicKey: publicKey, EncryptedPrivateKey: encryptedPrivate,
		Status: model.NodeCredentialStatusActive,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(confDir, "nginx.pid"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}

	target, err := New(node)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.PushSite(context.Background(), "example.com", "server { listen 80; }\n", true, true); err != nil {
		t.Fatalf("push site: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(confDir, "sites-available", "example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "server { listen 80; }\n" {
		t.Fatalf("content = %q", content)
	}
	targetPath, err := os.Readlink(filepath.Join(confDir, "sites-enabled", "example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if targetPath != filepath.Join(confDir, "sites-available", "example.com") {
		t.Fatalf("symlink target = %q", targetPath)
	}
	calls, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "-t") || !strings.Contains(string(calls), "-s reload") {
		t.Fatalf("nginx calls = %q", calls)
	}
}
