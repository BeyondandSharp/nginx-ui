package moduleapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// hostModeFixture is the app.ini the artifact reads plus the local paths the
// wizard reads and writes. No database file is created: the artifact must not
// need the controller SQLite database.
type hostModeFixture struct {
	confPath       string
	privateKeyPath string
	knownHostsPath string
}

func newHostModeFixture(t *testing.T) *hostModeFixture {
	t.Helper()
	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	require.NoError(t, os.MkdirAll(nginxDir, 0o755))
	privateKeyPath := filepath.Join(dir, "host_key")
	knownHostsPath := filepath.Join(dir, "known_hosts")

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = moduleapi-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = hostmodeapi

[nginx]
ConfigDir         = `+nginxDir+`
AccessLogPath     = `+filepath.Join(nginxDir, "access.log")+`
ErrorLogPath      = `+filepath.Join(nginxDir, "error.log")+`
PIDPath           = `+filepath.Join(dir, "nginx.pid")+`
HostPrivateKeyPath = `+privateKeyPath+`
HostKnownHostsPath = `+knownHostsPath+`

[node]
Name = moduleapi-test
Demo = false
`), 0o644))

	previousConfPath := cSettings.ConfPath
	previousNginx := *settings.NginxSettings
	t.Cleanup(func() {
		cache.Shutdown()
		cSettings.ConfPath = previousConfPath
		*settings.NginxSettings = previousNginx
	})

	return &hostModeFixture{
		confPath:       confPath,
		privateKeyPath: privateKeyPath,
		knownHostsPath: knownHostsPath,
	}
}

// previewParams is a valid snippet render request: the wizard sends the values
// the operator typed, nothing is stored.
const previewBody = `{"host_address":"203.0.113.10:22","host_user":"deploy","access_mode":"sftp"}`

func TestNewRequiresAReadableConfiguration(t *testing.T) {
	_, err := New("")
	require.Error(t, err)
	require.Contains(t, err.Error(), ConfigPathEnv)

	_, err = New(filepath.Join(t.TempDir(), "missing.ini"))
	require.Error(t, err)
}

// TestNewDoesNotRequireTheDatabase pins the initialization contract: the wizard
// handlers read settings and local SSH material only, so the artifact starts
// with no SQLite file and applies no migration.
func TestNewDoesNotRequireTheDatabase(t *testing.T) {
	fixture := newHostModeFixture(t)
	databasePath := filepath.Join(filepath.Dir(fixture.confPath), "hostmodeapi.db")
	require.NoFileExists(t, databasePath)

	server, err := New(fixture.confPath)
	require.NoError(t, err, "the host-mode artifact must not require the controller database")
	require.NoFileExists(t, databasePath, "the artifact must not create or migrate the database")

	response := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/host/setup/preview", Body: previewBody,
	})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
}

// TestServerServesTheMovedWizard proves the artifact answers the migrated host
// setup surface from the installer-exported app.ini.
func TestServerServesTheMovedWizard(t *testing.T) {
	fixture := newHostModeFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	preview := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/host/setup/preview", Body: previewBody,
	})
	require.Equal(t, http.StatusOK, preview.Status, string(preview.Body))
	require.Contains(t, preview.ContentType, "application/json")
	var rendered struct {
		ComposeSnippet  string `json:"compose_snippet"`
		AuthorizedKeys  string `json:"authorized_keys"`
		SudoersRequired bool   `json:"sudoers_required"`
	}
	require.NoError(t, json.Unmarshal(preview.Body, &rendered), string(preview.Body))
	require.NotEmpty(t, rendered.ComposeSnippet)
	require.NotEmpty(t, rendered.AuthorizedKeys)

	// The managed key path needs no second factor: it is the location the
	// wizard itself manages, and an absent key is a normal starting state.
	missing := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/host/setup/publickey",
	})
	require.Equal(t, http.StatusNotFound, missing.Status, string(missing.Body))
	require.JSONEq(t, `{"public_key":""}`, string(missing.Body))

	generated := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/host/setup/keypair",
		Body: `{"private_key_path":` + strconvQuote(fixture.privateKeyPath) + `}`,
	})
	require.Equal(t, http.StatusOK, generated.Status, string(generated.Body))
	var keypair struct {
		PublicKey  string `json:"public_key"`
		PrivateKey string `json:"private_key"`
	}
	require.NoError(t, json.Unmarshal(generated.Body, &keypair), string(generated.Body))
	require.Contains(t, keypair.PublicKey, "ssh-ed25519 ")
	require.Contains(t, keypair.PrivateKey, "PRIVATE KEY")
	require.FileExists(t, fixture.privateKeyPath)

	read := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/host/setup/publickey",
	})
	require.Equal(t, http.StatusOK, read.Status, string(read.Body))
	require.Contains(t, string(read.Body), "ssh-ed25519 ")

	deleted := server.Serve(context.Background(), Params{
		Method: http.MethodDelete, Path: "/api/host/setup/keypair",
	})
	require.Equal(t, http.StatusNoContent, deleted.Status, string(deleted.Body))
	require.NoFileExists(t, fixture.privateKeyPath)
}

// TestServerRestoresTheVerifiedTwoFactorContext covers the one caller state a
// handler checks itself: the public-key reader applies the stronger gate to an
// unmanaged key path, so the core forwards whether the caller already passed the
// verified two-factor step.
func TestServerRestoresTheVerifiedTwoFactorContext(t *testing.T) {
	fixture := newHostModeFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	unmanaged := "/tmp/nginx-ui-foreign-host-key"

	refused := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/host/setup/publickey",
		Query: "private_key_path=" + unmanaged,
	})
	require.Equal(t, http.StatusUnauthorized, refused.Status, string(refused.Body))
	require.Contains(t, string(refused.Body), "Two-factor authentication is required")

	allowed := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/host/setup/publickey",
		Query:             "private_key_path=" + unmanaged,
		VerifiedTwoFactor: true,
	})
	require.Equal(t, http.StatusNotFound, allowed.Status, string(allowed.Body))
	require.JSONEq(t, `{"public_key":""}`, string(allowed.Body))
}

// TestServerOnlyClaimsTheHostSetupSurface keeps the artifact from answering any
// route outside the wizard, including the core prefixes that stay core-owned.
func TestServerOnlyClaimsTheHostSetupSurface(t *testing.T) {
	fixture := newHostModeFixture(t)
	server, err := New(fixture.confPath)
	require.NoError(t, err)

	for _, params := range []Params{
		{Method: http.MethodGet, Path: "/api/settings"},
		{Method: http.MethodGet, Path: "/api/backup"},
		{Method: http.MethodGet, Path: "/api/host/setup"},
		{Method: http.MethodGet, Path: "/api/host/setup/unknown"},
		{Method: http.MethodGet, Path: "/api/host/other"},
		{Method: http.MethodGet, Path: "/api/host/setup/preview/extra"},
	} {
		response := server.Serve(context.Background(), params)
		require.Equal(t, http.StatusNotFound, response.Status,
			"%s %s: %s", params.Method, params.Path, string(response.Body))
	}

	// An action without a method or path is a protocol error, not a 404.
	require.Equal(t, http.StatusBadRequest, server.Serve(context.Background(), Params{}).Status)
}

// strconvQuote keeps the JSON body readable without importing strconv in the
// fixture body above.
func strconvQuote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(encoded)
}
