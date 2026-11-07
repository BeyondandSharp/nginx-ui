package coremodules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// testBuiltin is a compiled-in module used by the host tests. It exercises the
// optional action, router and lifecycle interfaces.
type testBuiltin struct {
	name      string
	mandatory bool
	handler   func(ctx context.Context, action string, params map[string]any) ([]byte, error)
	mounted   bool
}

func (b *testBuiltin) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name: b.name, Version: "1.0.0", APIVersion: "builtin.v1",
		Runtime: "builtin", Builtin: true, Mandatory: b.mandatory,
		Permissions: []string{"http"},
	}
}

func (b *testBuiltin) Handle(ctx context.Context, action string, params map[string]any) ([]byte, error) {
	if b.handler == nil {
		return nil, errors.New("no handler")
	}
	return b.handler(ctx, action, params)
}

func (b *testBuiltin) Mount(points MountPoints) {
	b.mounted = true
	points.Proxy.GET("/builtin/ping", func(c *gin.Context) { c.String(http.StatusOK, "pong") })
}

func newBuiltinTestHost(t *testing.T, items ...Builtin) *Host {
	t.Helper()
	host, err := New(Config{Root: t.TempDir(), Builtins: items})
	require.NoError(t, err)
	return host
}

func TestBuiltinIsRegisteredWithoutAnArtifact(t *testing.T) {
	builtin := &testBuiltin{
		name: "settings",
		handler: func(_ context.Context, action string, _ map[string]any) ([]byte, error) {
			return json.Marshal(map[string]any{"ok": true, "action": action})
		},
	}
	host := newBuiltinTestHost(t, builtin)

	state, ok := host.Status("settings")
	require.True(t, ok)
	require.True(t, state.Installed)
	require.True(t, state.Enabled)
	require.True(t, state.Active)
	require.True(t, state.Builtin)
	require.Equal(t, "healthy", state.Health)
	require.True(t, host.BuiltinAvailable("settings"))

	out, err := host.RunAction(context.Background(), "settings", "ping", nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true,"action":"ping"}`, string(out))
}

func TestMandatoryBuiltinCannotBeRemovedOrDisabled(t *testing.T) {
	host := newBuiltinTestHost(t, &testBuiltin{name: "settings", mandatory: true})

	err := host.Disable("settings")
	require.ErrorIs(t, err, ErrMandatory)
	err = host.SetEnabled("settings", false)
	require.ErrorIs(t, err, ErrMandatory)

	state, ok := host.Status("settings")
	require.True(t, ok)
	require.True(t, state.Installed)
	require.True(t, state.Enabled)
}

func TestOptionalBuiltinUninstallAndReinstall(t *testing.T) {
	root := t.TempDir()
	host, err := New(Config{Root: root, Builtins: []Builtin{&testBuiltin{name: "files"}}})
	require.NoError(t, err)

	require.NoError(t, host.Disable("files"))
	state, ok := host.Status("files")
	require.True(t, ok)
	require.False(t, state.Installed)
	require.False(t, state.Enabled)
	require.Equal(t, "uninstalled", state.Health)
	require.False(t, host.BuiltinAvailable("files"))

	// The uninstalled state survives a restart and can be undone.
	restarted, err := New(Config{Root: root, Builtins: []Builtin{&testBuiltin{name: "files"}}})
	require.NoError(t, err)
	state, ok = restarted.Status("files")
	require.True(t, ok)
	require.False(t, state.Installed)
	require.NoError(t, restarted.SetEnabled("files", true))
	state, _ = restarted.Status("files")
	require.True(t, state.Installed)
	require.True(t, state.Enabled)
}

func TestBuiltinMountsRoutesBehindGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	builtin := &testBuiltin{name: "files"}
	host := newBuiltinTestHost(t, builtin)
	engine := gin.New()
	host.MountBuiltins(MountPoints{Public: engine.Group(""), Local: engine.Group(""), Proxy: engine.Group("")})
	require.True(t, builtin.mounted)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/builtin/ping", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "pong", recorder.Body.String())

	require.NoError(t, host.Disable("files"))
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/builtin/ping", nil))
	require.Equal(t, http.StatusNotFound, recorder.Code)
}

func TestHardDependencyMustBeInstalledFirst(t *testing.T) {
	host := newBuiltinTestHost(t, &testBuiltin{name: "users-base"})
	artifact := []byte("consumer-binary")
	sum := sha256.Sum256(artifact)
	manifest := agentapi.ModuleManifest{
		Name: "users-ext", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "users-ext", SHA256: hex.EncodeToString(sum[:]),
		Dependencies: []string{"users-base"},
	}

	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)

	// Removing the dependency is blocked while a dependent is enabled.
	err = host.Disable("users-base")
	require.ErrorIs(t, err, ErrDependents)
	err = host.SetEnabled("users-base", false)
	require.ErrorIs(t, err, ErrDependents)

	// The dependent itself can be removed; then the dependency is free.
	require.NoError(t, host.Disable("users-ext"))
	require.NoError(t, host.Disable("users-base"))
}

func TestInstallRejectsMissingDependency(t *testing.T) {
	host := newBuiltinTestHost(t)
	artifact := []byte("consumer-binary")
	sum := sha256.Sum256(artifact)
	manifest := agentapi.ModuleManifest{
		Name: "users-ext", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "users-ext", SHA256: hex.EncodeToString(sum[:]),
		Dependencies: []string{"users-base"},
	}

	_, err := host.InstallArtifact(context.Background(), manifest, artifact)
	require.Error(t, err)
	require.Contains(t, err.Error(), `requires module "users-base"`)
}

func TestBuiltinConflictsWithInstalledModule(t *testing.T) {
	root := t.TempDir()
	host, err := New(Config{Root: root})
	require.NoError(t, err)
	artifact := []byte("settings-binary")
	sum := sha256.Sum256(artifact)
	manifest := agentapi.ModuleManifest{
		Name: "settings", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "settings", SHA256: hex.EncodeToString(sum[:]),
	}
	_, err = host.InstallArtifact(context.Background(), manifest, artifact)
	require.NoError(t, err)

	_, err = New(Config{Root: root, Builtins: []Builtin{&testBuiltin{name: "settings"}}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "conflicts with an installed module")
}

func TestBuiltinManifestValidation(t *testing.T) {
	require.Error(t, validateBuiltinManifest(agentapi.ModuleManifest{
		Name: "settings", Version: "1.0.0", APIVersion: "builtin.v1",
	}))
	require.NoError(t, validateBuiltinManifest(agentapi.ModuleManifest{
		Name: "settings", Version: "1.0.0", APIVersion: "builtin.v1", Builtin: true,
	}))
	require.Error(t, validateManifest(agentapi.ModuleManifest{
		Name: "third-party", Version: "1.0.0", APIVersion: "action.v1",
		Entry: "third-party", SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		Mandatory: true,
	}))
}
