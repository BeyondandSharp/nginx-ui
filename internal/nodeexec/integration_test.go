package nodeexec

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agent"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/config"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type recordingCore struct {
	info     agentapi.Info
	existing map[string]bool
	applied  []agentapi.ApplyRequest
}

func (r *recordingCore) Info(context.Context) (agentapi.Info, error) {
	return r.info, nil
}

func (r *recordingCore) Status(context.Context) (agentapi.Status, error) {
	return agentapi.Status{}, nil
}

func (r *recordingCore) Apply(_ context.Context, request *agentapi.ApplyRequest) (*agentapi.ApplyResult, error) {
	r.applied = append(r.applied, *request)
	return &agentapi.ApplyResult{State: agentapi.ApplyStateApplied}, nil
}

func (r *recordingCore) Test(context.Context) (agentapi.ControlResult, error) {
	return agentapi.ControlResult{OK: true}, nil
}

func (r *recordingCore) Reload(context.Context) (agentapi.ControlResult, error) {
	return agentapi.ControlResult{OK: true}, nil
}

func (r *recordingCore) Restart(context.Context) (agentapi.Operation, error) {
	return agentapi.Operation{ID: "op", State: "running"}, nil
}

func (r *recordingCore) Operation(context.Context, string) (agentapi.Operation, bool) {
	return agentapi.Operation{}, false
}

func (r *recordingCore) ReadFile(context.Context, string) (agentapi.FilePayload, error) {
	return agentapi.FilePayload{}, agentapi.ErrNotFound
}

func (r *recordingCore) StatFile(_ context.Context, path string) (agentapi.FileEntry, error) {
	if r.existing[path] {
		return agentapi.FileEntry{Path: path}, nil
	}
	return agentapi.FileEntry{}, agentapi.ErrNotFound
}

func (r *recordingCore) ListFiles(context.Context, string) ([]agentapi.FileEntry, error) {
	return nil, nil
}

func (r *recordingCore) ReadLogs(context.Context, string, int64, int) (agentapi.LogPage, error) {
	return agentapi.LogPage{}, nil
}

func (r *recordingCore) TailLogs(context.Context, string, io.Writer, bool) error { return nil }

func (r *recordingCore) ScanInventory(context.Context) (agentapi.Inventory, error) {
	return agentapi.Inventory{}, nil
}

func (r *recordingCore) Journal(context.Context) (agentapi.Journal, error) {
	return agentapi.Journal{}, nil
}

type targetFixture struct {
	target *Target
	core   *recordingCore
	layout agentapi.Layout
	server *httptest.Server
}

func newTargetFixture(t *testing.T) *targetFixture {
	t.Helper()
	originalInstanceID := settings.NodeSettings.InstanceID
	originalCryptoSecret := settings.CryptoSettings.Secret
	t.Cleanup(func() {
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.CryptoSettings.Secret = originalCryptoSecret
		model.Use(nil)
	})
	settings.NodeSettings.InstanceID = "11111111-1111-4111-8111-111111111111"
	settings.CryptoSettings.Secret = "nodeexec-integration-root"

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(&model.Node{}, &model.NodeCredential{}); err != nil {
		t.Fatal(err)
	}
	model.Use(database)

	root := t.TempDir()
	layout := agentapi.Layout{
		ConfigDir:           filepath.Join(root, "nginx"),
		SitesAvailableDir:   filepath.Join(root, "nginx", "sites-available"),
		SitesEnabledDir:     filepath.Join(root, "nginx", "sites-enabled"),
		StreamsAvailableDir: filepath.Join(root, "nginx", "streams-available"),
		StreamsEnabledDir:   filepath.Join(root, "nginx", "streams-enabled"),
		CertDirs:            []string{filepath.Join(root, "nginx", "ssl")},
	}
	core := &recordingCore{
		info:     agentapi.Info{Layout: layout, Capabilities: agentapi.AllCapabilities()},
		existing: map[string]bool{},
	}
	dataDir := t.TempDir()
	store, err := agent.OpenStore(dataDir, "")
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
	serverCfg := &config.Config{
		Server: config.Server{Host: "127.0.0.1", Port: 9001},
		Node:   config.Node{DataDir: dataDir, BootstrapSecret: "bootstrap"},
		Agent:  config.Agent{MaxBodyBytes: 16 << 20},
	}
	agentServer, err := agent.New(serverCfg, core, store, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(agentServer.Handler())
	t.Cleanup(server.Close)
	if server.URL == "" {
		t.Fatal("test server has no URL")
	}

	node := &model.Node{
		Name:             "edge",
		URL:              server.URL,
		Kind:             model.NodeKindRuntime,
		AuthMethod:       model.NodeAuthMethodPaired,
		CredentialStatus: model.NodeCredentialStatusActive,
		Enabled:          true,
	}
	if err := database.Create(node).Error; err != nil {
		t.Fatal(err)
	}
	encryptedPrivate, err := nodeauth.EncryptPrivateCredential(nodeauth.SigningCredentialPurpose(paired.CredentialID), privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&model.NodeCredential{
		NodeID:              node.ID,
		CredentialID:        paired.CredentialID,
		TargetInstanceID:    paired.TargetInstanceID,
		PublicKey:           publicKey,
		EncryptedPrivateKey: encryptedPrivate,
		Status:              model.NodeCredentialStatusActive,
	}).Error; err != nil {
		t.Fatal(err)
	}

	target, err := New(node)
	if err != nil {
		t.Fatal(err)
	}
	return &targetFixture{target: target, core: core, layout: layout, server: server}
}

func TestRuntimeTargetInfoAndSite(t *testing.T) {
	fixture := newTargetFixture(t)
	info, err := fixture.target.Info(context.Background())
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Layout.ConfigDir != fixture.layout.ConfigDir {
		t.Fatalf("layout = %+v", info.Layout)
	}

	if err := fixture.target.PushSite(context.Background(), "example.com", "server {}\n", true, true); err != nil {
		t.Fatalf("push site: %v", err)
	}
	if len(fixture.core.applied) != 1 {
		t.Fatalf("apply count = %d", len(fixture.core.applied))
	}
	request := fixture.core.applied[0]
	if len(request.Ops) != 4 {
		t.Fatalf("ops = %+v", request.Ops)
	}
	available := filepath.Join(fixture.layout.SitesAvailableDir, "example.com")
	enabled := filepath.Join(fixture.layout.SitesEnabledDir, "example.com")
	if request.Ops[0].Type != agentapi.OpMkdir || request.Ops[0].Path != filepath.Dir(available) {
		t.Fatalf("mkdir available op = %+v", request.Ops[0])
	}
	if request.Ops[1].Type != agentapi.OpWrite || request.Ops[1].Path != available {
		t.Fatalf("write op = %+v", request.Ops[1])
	}
	if request.Ops[2].Type != agentapi.OpMkdir || request.Ops[2].Path != filepath.Dir(enabled) {
		t.Fatalf("mkdir enabled op = %+v", request.Ops[2])
	}
	if request.Ops[3].Type != agentapi.OpSymlink || request.Ops[3].Path != enabled || request.Ops[3].Target != available {
		t.Fatalf("symlink op = %+v", request.Ops[3])
	}
	if !request.Nginx.Test || !request.Nginx.Reload {
		t.Fatalf("nginx options = %+v", request.Nginx)
	}
}

func TestRuntimeTargetEnableDisableRenameDelete(t *testing.T) {
	fixture := newTargetFixture(t)
	ctx := context.Background()
	if err := fixture.target.PushEnable(ctx, KindSite, "example.com"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := fixture.target.PushDisable(ctx, KindSite, "example.com"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := fixture.target.PushRename(ctx, KindSite, "old", "new", true); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := fixture.target.PushDelete(ctx, KindSite, "new"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(fixture.core.applied) != 4 {
		t.Fatalf("apply count = %d", len(fixture.core.applied))
	}
}

func TestRuntimeTargetCertificate(t *testing.T) {
	fixture := newTargetFixture(t)
	certPath := filepath.Join(fixture.layout.CertDirs[0], "example.com.crt")
	keyPath := filepath.Join(fixture.layout.CertDirs[0], "example.com.key")
	if err := fixture.target.PushCertificate(context.Background(), certPath, keyPath, []byte("cert"), []byte("key"), true); err != nil {
		t.Fatalf("certificate: %v", err)
	}
	request := fixture.core.applied[0]
	if len(request.Ops) != 2 {
		t.Fatalf("ops = %+v", request.Ops)
	}
	if request.Ops[0].Mode != "0644" || request.Ops[1].Mode != "0600" {
		t.Fatalf("modes = %q %q", request.Ops[0].Mode, request.Ops[1].Mode)
	}
	if !request.Nginx.Reload {
		t.Fatal("certificate push did not request a reload")
	}
}

func TestRuntimeTargetSkipsExistingFilesThroughShellStat(t *testing.T) {
	fixture := newTargetFixture(t)
	existingPath := filepath.Join(fixture.layout.ConfigDir, "conf.d", "exists.conf")
	fixture.core.existing[existingPath] = true

	skipped, err := fixture.target.PushConfigFiles(context.Background(), []ConfigFile{{
		BaseDir: "conf.d", Name: "exists.conf", Content: "server {}\n",
	}}, false)
	if err != nil {
		t.Fatalf("push config files: %v", err)
	}
	if len(skipped) != 1 || skipped[0] != existingPath {
		t.Fatalf("skipped = %+v", skipped)
	}
	if len(fixture.core.applied) != 0 {
		t.Fatalf("applied = %d", len(fixture.core.applied))
	}
}
