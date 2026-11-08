package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/config"
	"github.com/stretchr/testify/require"
)

type fakeCore struct {
	info        agentapi.Info
	status      agentapi.Status
	applyErr    error
	applyResult *agentapi.ApplyResult
	lastApply   *agentapi.ApplyRequest
	operations  map[string]agentapi.Operation
	files       map[string]agentapi.FilePayload
	entries     []agentapi.FileEntry
	logPage     agentapi.LogPage
	journal     agentapi.Journal
	inventory   agentapi.Inventory
}

func (f *fakeCore) Info(context.Context) (agentapi.Info, error) { return f.info, nil }
func (f *fakeCore) Status(context.Context) (agentapi.Status, error) {
	return f.status, nil
}
func (f *fakeCore) Apply(_ context.Context, request *agentapi.ApplyRequest) (*agentapi.ApplyResult, error) {
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	f.lastApply = request
	if f.applyResult != nil {
		return f.applyResult, nil
	}
	return &agentapi.ApplyResult{State: agentapi.ApplyStateApplied}, nil
}
func (f *fakeCore) Test(context.Context) (agentapi.ControlResult, error) {
	return agentapi.ControlResult{OK: true}, nil
}
func (f *fakeCore) Reload(context.Context) (agentapi.ControlResult, error) {
	return agentapi.ControlResult{OK: true}, nil
}
func (f *fakeCore) Restart(context.Context) (agentapi.Operation, error) {
	return agentapi.Operation{ID: "op-1", Action: "restart", State: "running"}, nil
}
func (f *fakeCore) Operation(_ context.Context, id string) (agentapi.Operation, bool) {
	operation, ok := f.operations[id]
	return operation, ok
}
func (f *fakeCore) ReadFile(_ context.Context, path string) (agentapi.FilePayload, error) {
	payload, ok := f.files[path]
	if !ok {
		return agentapi.FilePayload{}, agentapi.ErrNotFound
	}
	return payload, nil
}
func (f *fakeCore) StatFile(context.Context, string) (agentapi.FileEntry, error) {
	return agentapi.FileEntry{}, nil
}
func (f *fakeCore) ListFiles(context.Context, string) ([]agentapi.FileEntry, error) {
	return f.entries, nil
}
func (f *fakeCore) ReadLogs(context.Context, string, int64, int) (agentapi.LogPage, error) {
	return f.logPage, nil
}
func (f *fakeCore) TailLogs(_ context.Context, _ string, writer io.Writer, _ bool) error {
	_, err := writer.Write([]byte("line\n"))
	return err
}
func (f *fakeCore) Journal(context.Context) (agentapi.Journal, error) { return f.journal, nil }
func (f *fakeCore) ScanInventory(context.Context) (agentapi.Inventory, error) {
	return f.inventory, nil
}

type testEnv struct {
	server   *Server
	core     *fakeCore
	store    *Store
	credID   string
	instance string
	private  ed25519.PrivateKey
	handler  http.Handler
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	store, err := OpenStore(t.TempDir(), "")
	require.NoError(t, err)
	cfg := &config.Config{
		Server: config.Server{Host: "127.0.0.1", Port: 9001},
		Node:   config.Node{DataDir: t.TempDir(), BootstrapSecret: "bootstrap-secret"},
		Agent:  config.Agent{MaxBodyBytes: 16 << 20},
	}
	core := &fakeCore{
		info:       agentapi.Info{Nginx: agentapi.NginxInfo{Version: "1.27.0"}},
		operations: map[string]agentapi.Operation{"op-1": {ID: "op-1", State: "running"}},
		files:      map[string]agentapi.FilePayload{"/etc/nginx/nginx.conf": {Path: "/etc/nginx/nginx.conf", Content: "ok", Encoding: "utf8"}},
		logPage:    agentapi.LogPage{Path: "/var/log/nginx/access.log", Lines: []string{"one"}},
	}
	server, err := New(cfg, core, store, "test-agent", slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	result, err := store.Pair(context.Background(), "11111111-1111-4111-8111-111111111111", public)
	require.NoError(t, err)

	return &testEnv{
		server:   server,
		core:     core,
		store:    store,
		credID:   result.CredentialID,
		instance: store.InstanceID(),
		private:  private,
		handler:  server.Handler(),
	}
}

func (e *testEnv) signed(t *testing.T, method, path string, body []byte) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	require.NoError(t, signing.SignRequestWithKey(request, e.credID, e.instance, e.private, time.Now()))
	return request
}

func decodeData[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var envelope struct {
		Data T `json:"data"`
	}
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&envelope))
	return envelope.Data
}

func TestHealthIsPublic(t *testing.T) {
	env := newTestEnv(t)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, agentapi.PathHealth, nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	health := decodeData[agentapi.Health](t, recorder)
	require.Equal(t, "ok", health.Status)
	require.Equal(t, "test-agent", health.Version)
}

func TestRuntimeEndpointsRequirePairedSignature(t *testing.T) {
	env := newTestEnv(t)

	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, agentapi.PathInfo, nil))
	require.Equal(t, http.StatusUnauthorized, recorder.Code)

	sharedRequest := httptest.NewRequest(http.MethodGet, agentapi.PathInfo, nil)
	require.NoError(t, signing.SignRequestWithSharedSecret(sharedRequest, []byte("bootstrap-secret"), time.Now()))
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, sharedRequest)
	require.Equal(t, http.StatusForbidden, recorder.Code)

	request := env.signed(t, http.MethodGet, agentapi.PathInfo, nil)
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	info := decodeData[agentapi.Info](t, recorder)
	require.Equal(t, env.instance, info.InstanceID)
	require.Equal(t, "test-agent", info.AgentVersion)
	require.Contains(t, info.Capabilities, agentapi.CapabilityModules)
}

func TestModuleHostIsAlwaysAvailable(t *testing.T) {
	env := newTestEnv(t)
	request := env.signed(t, http.MethodGet, agentapi.PathModules, nil)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

func TestApplyValidatesAndForwards(t *testing.T) {
	env := newTestEnv(t)
	env.core.applyResult = &agentapi.ApplyResult{State: agentapi.ApplyStateApplied}

	body := []byte(`{"reason":"test","ops":[{"type":"write","path":"/etc/nginx/nginx.conf","content":"worker_processes 1;"}],"nginx":{"test":true,"reload":true}}`)
	request := env.signed(t, http.MethodPost, agentapi.PathApply, body)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NotNil(t, env.core.lastApply)
	require.Len(t, env.core.lastApply.Ops, 1)
	require.True(t, env.core.lastApply.Nginx.Test)

	invalid := env.signed(t, http.MethodPost, agentapi.PathApply, []byte(`{"ops":[{"type":"write","path":"relative"}]}`))
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, invalid)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestModuleHTTPActionWrapsRawBody(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell module test")
	}
	host, err := coremodules.New(coremodules.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nwhile read line; do printf '%s\\n' 'console.log(1)'; done\n")
	sum := sha256.Sum256(script)
	manifest := agentapi.ModuleManifest{
		Name: "page", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "page.sh", SHA256: hex.EncodeToString(sum[:]), Runtime: "worker",
		Permissions: []string{"http"},
	}
	if _, err := host.InstallArtifact(context.Background(), manifest, script); err != nil {
		t.Fatal(err)
	}
	server := &Server{modules: host, logger: slog.Default()}

	body, _ := json.Marshal(agentapi.ModuleActionRequest{Module: "page", Action: "http", Params: map[string]any{"path": "index.js"}})
	request := httptest.NewRequest(http.MethodPost, agentapi.PathModuleAction, bytes.NewReader(body))
	recorder := httptest.NewRecorder()

	server.handleModuleAction(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", recorder.Code, recorder.Body.String())
	}
	var envelope struct {
		Data modulehttp.Envelope `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.ContentType != "text/plain; charset=utf-8" || envelope.Data.Body != "console.log(1)" {
		t.Fatalf("unexpected envelope %+v", envelope.Data)
	}
}

func TestNginxControlEndpointsUseCore(t *testing.T) {
	env := newTestEnv(t)

	for _, path := range []string{agentapi.PathNginxTest, agentapi.PathNginxReload} {
		request := env.signed(t, http.MethodPost, path, nil)
		recorder := httptest.NewRecorder()
		env.handler.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		result := decodeData[agentapi.ControlResult](t, recorder)
		require.True(t, result.OK)
	}

	request := env.signed(t, http.MethodPost, agentapi.PathNginxRestart, nil)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	operation := decodeData[agentapi.Operation](t, recorder)
	require.Equal(t, "op-1", operation.ID)

	request = env.signed(t, http.MethodGet, agentapi.PathOperations+"?id=op-1", nil)
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	snapshot := decodeData[agentapi.Operation](t, recorder)
	require.Equal(t, "op-1", snapshot.ID)

	request = env.signed(t, http.MethodGet, agentapi.PathOperations+"?id=missing", nil)
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusNotFound, recorder.Code)

	request = env.signed(t, http.MethodGet, agentapi.PathOperations, nil)
	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestInventoryEndpointReturnsLocalFiles(t *testing.T) {
	env := newTestEnv(t)
	env.core.inventory = agentapi.Inventory{Entries: []agentapi.InventoryEntry{{
		Name: "example.com", Path: "/etc/nginx/sites-available/example.com", Kind: "site", Enabled: true,
	}}}
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, env.signed(t, http.MethodGet, agentapi.PathInventory, nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	inventory := decodeData[agentapi.Inventory](t, recorder)
	require.Len(t, inventory.Entries, 1)
	require.Equal(t, "site", inventory.Entries[0].Kind)
	require.True(t, inventory.Entries[0].Enabled)
}

func TestFilePrimitivesEndpoint(t *testing.T) {
	env := newTestEnv(t)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, env.signed(t, http.MethodGet, agentapi.PathFilesRead+"?path=/etc/nginx/nginx.conf", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	payload := decodeData[agentapi.FilePayload](t, recorder)
	require.Equal(t, "ok", payload.Content)

	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, env.signed(t, http.MethodGet, agentapi.PathFilesRead, nil))
	require.Equal(t, http.StatusBadRequest, recorder.Code)

	recorder = httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, env.signed(t, http.MethodGet, agentapi.PathFilesList+"?dir=/etc/nginx", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
}
