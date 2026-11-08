//go:build unembed

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// hostModePreviewBody is a valid snippet render request: the wizard sends the
// values the operator typed, so the artifact can render the templates without
// persisting anything.
const hostModePreviewBody = `{"host_address":"203.0.113.10:22","host_user":"deploy","access_mode":"sftp"}`

// hostModeTestEnvironment bundles the app.ini the artifact reads, the local
// paths the wizard manages and the identities the gate matrix uses.
type hostModeTestEnvironment struct {
	admin          *model.User
	otpUser        *model.User
	token          string
	otpToken       string
	secureSession  string
	confPath       string
	privateKeyPath string
	knownHostsPath string
}

// setupHostModeExternalization prepares the controller database, the app.ini
// and the artifact. The app.ini points the managed key paths at the test
// directory so the wizard never touches /etc, and names a database file that
// does not exist: the artifact must answer the wizard without opening the
// controller database.
func setupHostModeExternalization(t *testing.T) *hostModeTestEnvironment {
	t.Helper()
	admin := setupRouterTestEnvironment(t)

	otpUser := &model.User{
		Model:     model.Model{ID: 2},
		Name:      "otp-host-mode",
		Status:    true,
		Language:  "en",
		OTPSecret: []byte("otp-enabled"),
	}
	require.NoError(t, model.UseDB().Create(otpUser).Error)

	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	require.NoError(t, os.MkdirAll(nginxDir, 0o755))
	privateKeyPath := filepath.Join(dir, "host_key")
	knownHostsPath := filepath.Join(dir, "known_hosts")

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = host-mode-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = hostmoderouter

[nginx]
ConfigDir          = `+nginxDir+`
AccessLogPath      = `+filepath.Join(nginxDir, "access.log")+`
ErrorLogPath       = `+filepath.Join(nginxDir, "error.log")+`
PIDPath            = `+filepath.Join(dir, "nginx.pid")+`
HostAddress        = 203.0.113.10:22
HostUser           = deploy
HostAccessMode     = sftp
HostPrivateKeyPath = `+privateKeyPath+`
HostKnownHostsPath = `+knownHostsPath+`

[node]
Name = host-mode-router-test
Demo = false
`), 0o644))

	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() { cSettings.ConfPath = previousConfPath })
	// The installer exports the core configuration path to the artifact, and
	// it reinstalls when the value changes.
	cSettings.ConfPath = confPath

	payload, err := internaluser.GenerateJWT(admin)
	require.NoError(t, err)
	otpPayload, err := internaluser.GenerateJWT(otpUser)
	require.NoError(t, err)

	InstallArtifactModule(t, "host-mode")
	return &hostModeTestEnvironment{
		admin: admin, otpUser: otpUser,
		token: payload.Token, otpToken: otpPayload.Token,
		secureSession:  internaluser.SetSecureSessionID(otpUser.ID),
		confPath:       confPath,
		privateKeyPath: privateKeyPath,
		knownHostsPath: knownHostsPath,
	}
}

// hostModeRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be reused asynchronously.
func hostModeRequest(t *testing.T, method, path string, body []byte, token, session string) *httptest.ResponseRecorder {
	t.Helper()
	return hostModeNodeRequest(t, method, path, body, token, session, 0)
}

// hostModeNodeRequest is hostModeRequest for a request that selects a node by
// X-Node-ID, which is how the browser scopes a proxy call.
func hostModeNodeRequest(t *testing.T, method, path string, body []byte, token, session string, nodeID uint64) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		request.Header.Set("X-Secure-Session-ID", session)
	}
	if nodeID != 0 {
		request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

// hostModeRouteHandlerString returns the Gin handler name registered for a
// route, used to prove the artifact wrapper is the one registered.
func hostModeRouteHandlerString(t *testing.T, method, path string) string {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	for _, route := range cosyRouter.GetEngine().Routes() {
		if route.Method == method && route.Path == path {
			return route.Handler
		}
	}
	return ""
}

// hostModeInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func hostModeInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "host-mode", "1.0.0", artifactModuleName("host-mode"))
}

type hostModeNavigationPageState struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}

func hostModeNavigationPage(t *testing.T, token string) (*hostModeNavigationPageState, bool) {
	t.Helper()
	response := hostModeRequest(t, http.MethodGet, "/api/modules/navigation", nil, token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []hostModeNavigationPageState `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == "/preference/nginx-host-setup" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestHostModeArtifactServesTheMovedWizard proves the migrated wizard is
// answered by the artifact process. A 200 also proves the artifact does not
// need the controller database: app.ini names a database file that the fixture
// never creates.
func TestHostModeArtifactServesTheMovedWizard(t *testing.T) {
	env := setupHostModeExternalization(t)
	require.NoFileExists(t, filepath.Join(filepath.Dir(env.confPath), "hostmoderouter.db"))

	preview := hostModeRequest(t, http.MethodPost, "/api/host/setup/preview",
		[]byte(hostModePreviewBody), env.token, "")
	require.Equal(t, http.StatusOK, preview.Code, preview.Body.String())
	require.Contains(t, preview.Header().Get("Content-Type"), "application/json")
	var rendered struct {
		ComposeSnippet string `json:"compose_snippet"`
		AuthorizedKeys string `json:"authorized_keys"`
	}
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &rendered), preview.Body.String())
	require.NotEmpty(t, rendered.ComposeSnippet)
	require.NotEmpty(t, rendered.AuthorizedKeys)

	// The configured managed key path does not exist yet, which the wizard
	// treats as a normal starting state and needs no second factor for.
	missing := hostModeRequest(t, http.MethodGet, "/api/host/setup/publickey", nil, env.token, "")
	require.Equal(t, http.StatusNotFound, missing.Code, missing.Body.String())
	require.JSONEq(t, `{"public_key":""}`, missing.Body.String())

	// A gated mutation: generating the keypair needs a verified two-factor
	// session, which the OTP user supplies.
	generated := hostModeRequest(t, http.MethodPost, "/api/host/setup/keypair",
		nil, env.otpToken, env.secureSession)
	require.Equal(t, http.StatusOK, generated.Code, generated.Body.String())
	var keypair struct {
		PublicKey  string `json:"public_key"`
		PrivateKey string `json:"private_key"`
	}
	require.NoError(t, json.Unmarshal(generated.Body.Bytes(), &keypair), generated.Body.String())
	require.Contains(t, keypair.PublicKey, "ssh-ed25519 ")
	require.Contains(t, keypair.PrivateKey, "PRIVATE KEY")
	require.FileExists(t, env.privateKeyPath)

	read := hostModeRequest(t, http.MethodGet, "/api/host/setup/publickey", nil, env.token, "")
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())
	require.Contains(t, read.Body.String(), "ssh-ed25519 ")

	deleted := hostModeRequest(t, http.MethodDelete, "/api/host/setup/keypair",
		nil, env.otpToken, env.secureSession)
	require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	require.NoFileExists(t, env.privateKeyPath)
}

// TestHostModeRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated prefix.
func TestHostModeRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupHostModeExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/host/setup/preview"},
			{http.MethodPost, "/api/host/setup/preview"},
			{http.MethodGet, "/api/host/setup/publickey"},
			{http.MethodPost, "/api/host/setup/keypair"},
			{http.MethodDelete, "/api/host/setup/keypair"},
			{http.MethodGet, "/api/host/setup/ssh-targets"},
			{http.MethodPost, "/api/host/setup/host-key/trust"},
		} {
			response := hostModeRequest(t, target.method, target.path, nil, token, "")
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestHostModeSecureSessionAndTwoFactorGatesStayAheadOfTheArtifact keeps the
// step-up gates on the moved routes: the secure session is required for the
// whole wizard, the mutations additionally require a verified second factor,
// and the public-key reader keeps its conditional check for an unmanaged path.
// The gates survive an artifact uninstall because router/routers.go owns them.
func TestHostModeSecureSessionAndTwoFactorGatesStayAheadOfTheArtifact(t *testing.T) {
	env := setupHostModeExternalization(t)
	unmanaged := "/tmp/nginx-ui-foreign-host-key"

	requireGates := func(installed bool) {
		// The OTP user has a second factor but no secure session yet.
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/host/setup/preview"},
			{http.MethodGet, "/api/host/setup/publickey"},
			{http.MethodPost, "/api/host/setup/keypair"},
		} {
			response := hostModeRequest(t, target.method, target.path, nil, env.otpToken, "")
			require.Equal(t, http.StatusUnauthorized, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.Contains(t, response.Body.String(), "Secure Session ID is empty")
		}

		// A user without a second factor passes the secure-session gate but
		// not the verified-two-factor gate on a mutation.
		mutation := hostModeRequest(t, http.MethodPost, "/api/host/setup/keypair", nil, env.token, "")
		require.Equal(t, http.StatusUnauthorized, mutation.Code, mutation.Body.String())
		require.Contains(t, mutation.Body.String(),
			"Two-factor authentication is required to change the host SSH setup")
		require.NoFileExists(t, env.privateKeyPath)

		if !installed {
			// Without the artifact the route still runs the gates and then
			// answers 404: the core handler is only the runtime-node fallback,
			// so a removed wizard really removes the API.
			preview := hostModeRequest(t, http.MethodGet, "/api/host/setup/preview", nil, env.token, "")
			require.Equal(t, http.StatusNotFound, preview.Code, preview.Body.String())
			return
		}

		preview := hostModeRequest(t, http.MethodGet, "/api/host/setup/preview", nil, env.token, "")
		require.Equal(t, http.StatusOK, preview.Code, preview.Body.String())

		// The public-key reader keeps its own stronger gate for an unmanaged
		// path. The verified state the core forwards is restored in the
		// artifact, and a client-supplied proof field cannot replace it.
		for _, query := range []string{
			"?private_key_path=" + unmanaged,
			"?private_key_path=" + unmanaged + "&__nginx_ui_proxy_verified_two_factor=true",
		} {
			refused := hostModeRequest(t, http.MethodGet, "/api/host/setup/publickey"+query, nil, env.token, "")
			require.Equal(t, http.StatusUnauthorized, refused.Code, refused.Body.String())
		}
		allowed := hostModeRequest(t, http.MethodGet, "/api/host/setup/publickey?private_key_path="+unmanaged,
			nil, env.otpToken, env.secureSession)
		require.Equal(t, http.StatusNotFound, allowed.Code, allowed.Body.String())
		require.JSONEq(t, `{"public_key":""}`, allowed.Body.String())
	}
	requireGates(true)

	UninstallArtifactModule(t, "host-mode")
	requireGates(false)
	InstallArtifactModule(t, "host-mode")
	requireGates(true)
}

// TestHostModeRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core handler, while a local full core and a full-node
// context dispatch to the artifact.
func TestHostModeRouteHandlerSelectsWhoServes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name        string
		node        *model.Node
		wantRuntime bool
	}{
		{name: "local full core", node: nil, wantRuntime: false},
		{name: "runtime node", node: &model.Node{Kind: model.NodeKindRuntime}, wantRuntime: true},
		{name: "full node", node: &model.Node{Kind: model.NodeKindFull}, wantRuntime: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runtimeServed, artifactServed := false, false
			handler := hostModeRouteHandler(
				func(*gin.Context) { runtimeServed = true },
				func(*gin.Context) { artifactServed = true },
			)
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest(http.MethodGet, "/api/host/setup/preview", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// TestHostModeRuntimeNodeKeepsTheCoreOwnedRoute keeps the pre-migration proxy
// behavior for a runtime node: /api/host/setup is not a runtime route prefix,
// so the Proxy middleware answers the capability error before the artifact
// wrapper runs. The route itself stays registered by router/routers.go, which
// is what lets the core handler be the fallback.
func TestHostModeRuntimeNodeKeepsTheCoreOwnedRoute(t *testing.T) {
	env := setupHostModeExternalization(t)
	node := &model.Node{
		Name:    "host-mode-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)

	response := hostModeNodeRequest(t, http.MethodGet, "/api/host/setup/preview", nil, env.token, "", node.ID)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Equal(t, "capability_unsupported", payload.Code)
	require.Contains(t, payload.Message, "runtime node")

	// Every moved route is registered through the artifact wrapper, so the
	// runtime-node branch and the dispatcher stay one code path.
	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/host/setup/preview"},
		{http.MethodPost, "/api/host/setup/preview"},
		{http.MethodGet, "/api/host/setup/publickey"},
		{http.MethodPost, "/api/host/setup/keypair"},
		{http.MethodGet, "/api/host/setup/ssh-targets"},
		{http.MethodPost, "/api/host/setup/host-key/trust"},
		{http.MethodDelete, "/api/host/setup/host-key"},
	} {
		handler := hostModeRouteHandlerString(t, target.method, target.path)
		require.Contains(t, handler, "hostModeRouteHandler",
			"%s %s is not dispatched through the host-mode wrapper", target.method, target.path)
	}
}

// TestHostModeModuleIsListedAsAnExternalModule checks the manifest, the page
// attribution and that no compiled host-mode builtin remains.
func TestHostModeModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupHostModeExternalization(t)

	response := hostModeRequest(t, http.MethodGet, "/api/plugins", nil, env.token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
				Pages            []string          `json:"pages"`
				CapabilityScopes map[string]string `json:"capability_scopes"`
				LegacyRoutes     []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
				Env map[string]string `json:"env"`
			} `json:"manifest"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	var found bool
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "host-mode" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "host-mode is still a builtin")
		require.Contains(t, plugin.Manifest.Permissions, "http")
		require.Contains(t, plugin.Manifest.Permissions, "secrets")
		require.Equal(t, []string{"host-mode"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"files"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["files"])
		require.Equal(t, []string{"/preference/nginx-host-setup"}, plugin.Manifest.Pages)
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.ElementsMatch(t, []string{"/api/host/setup"}, prefixes,
			"the artifact must claim only the host setup surface")
	}
	require.True(t, found, "the host-mode artifact is not registered")

	page, found := hostModeNavigationPage(t, env.token)
	require.True(t, found, "the host setup page is not attributed to the host-mode artifact")
	require.Equal(t, "host-mode", page.Module)
	require.True(t, page.Enabled)
}

// TestHostModeModuleLifecycle covers disable, enable, remove, purge and
// reinstall. The artifact serves the wizard; a missing artifact is a 404 rather
// than a fallback to a compiled handler.
func TestHostModeModuleLifecycle(t *testing.T) {
	env := setupHostModeExternalization(t)
	require.FileExists(t, hostModeInstalledArtifact(t))

	// The preview route is the artifact liveness signal; a managed public-key
	// read also answers 404 when the managed key is absent, so it cannot tell
	// an installed wizard from a missing one.
	preview := func() int {
		return hostModeRequest(t, http.MethodGet, "/api/host/setup/preview", nil, env.token, "").Code
	}
	require.Equal(t, http.StatusOK, preview())

	response := hostModeRequest(t, http.MethodPost, "/api/plugins/host-mode/disable", nil, env.token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, preview())
	require.FileExists(t, hostModeInstalledArtifact(t), "disabling a module must keep its artifact")
	page, found := hostModeNavigationPage(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled host-mode module must hide the page")

	response = hostModeRequest(t, http.MethodPost, "/api/plugins/host-mode/enable", nil, env.token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, preview())

	response = hostModeRequest(t, http.MethodDelete, "/api/plugins/host-mode", nil, env.token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, preview())
	require.NoFileExists(t, hostModeInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = hostModeNavigationPage(t, env.token)
	require.False(t, found, "removing the host-mode module must hide the page")

	InstallArtifactModule(t, "host-mode")
	require.Equal(t, http.StatusOK, preview())
	require.FileExists(t, hostModeInstalledArtifact(t))
	page, found = hostModeNavigationPage(t, env.token)
	require.True(t, found)
	require.True(t, page.Enabled)

	response = hostModeRequest(t, http.MethodDelete, "/api/plugins/host-mode?purge=true", nil, env.token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, preview())
	require.NoFileExists(t, hostModeInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "host-mode")
	require.Equal(t, http.StatusOK, preview())
	require.FileExists(t, hostModeInstalledArtifact(t))
}
