//go:build unembed

package router

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
)

// terminalTestEnvironment bundles the database, the installed terminal
// artifact and the credentials of one terminal matrix test.
type terminalTestEnvironment struct {
	user       *model.User
	token      string
	queryToken string
}

// setupTerminalExternalization prepares the database and installs the terminal
// controller artifact. The shell is pinned to /bin/sh so the WebSocket test
// does not depend on the login prompt the default start command opens.
func setupTerminalExternalization(t *testing.T) *terminalTestEnvironment {
	t.Helper()
	// The service-token verifier needs a stable key, and the user row stores
	// AES-encrypted recovery codes, so the secret must be set before the test
	// database creates the account.
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NodeSettings.InstanceID = originalInstanceID
	})
	settings.CryptoSettings.Secret = "terminal-externalization-test-verifier-key"
	settings.NodeSettings.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"

	currentUser := setupRouterTestEnvironment(t)
	require.NoError(t, model.UseDB().AutoMigrate(&model.MCPServiceToken{}))

	originalStartCmd := settings.TerminalSettings.StartCmd
	settings.TerminalSettings.StartCmd = "/bin/sh"
	t.Cleanup(func() { settings.TerminalSettings.StartCmd = originalStartCmd })

	InstallArtifactModule(t, "terminal-controller")

	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	return &terminalTestEnvironment{
		user: currentUser, token: payload.Token,
		queryToken: queryToken(t, currentUser),
	}
}

// serveTerminalWebSocket rebuilds the engine for every handshake, like the
// metrics matrix. Reusing one engine makes gin recycle the pooled context
// while the audit logger still reads it on its own goroutine.
func serveTerminalWebSocket(t *testing.T, request *http.Request) *hijackableRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	recorder := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	cosyRouter.GetEngine().ServeHTTP(recorder, request)
	return recorder
}

// terminalRequest calls one HTTP plugin-management endpoint with a bearer
// token.
func terminalRequest(t *testing.T, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(recorder, request)
	return recorder
}

// terminalNavigation returns the /terminal navigation page.
func terminalNavigation(t *testing.T, token string) (page *struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}, found bool) {
	t.Helper()
	response := terminalRequest(t, http.MethodGet, "/api/modules/navigation", token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []struct {
			Path    string `json:"path"`
			Module  string `json:"module"`
			Enabled bool   `json:"enabled"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == "/terminal" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

func TestTerminalRejectsUnauthenticatedAndInvalidTokens(t *testing.T) {
	setupTerminalExternalization(t)

	for _, path := range []string{"/api/pty", "/api/pty?token=not-a-valid-token"} {
		t.Run(path, func(t *testing.T) {
			recorder := serveTerminalWebSocket(t, newWebSocketUpgradeRequest(path, "http://example.com"))
			require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
			require.False(t, recorder.hijacked, "an unauthenticated handshake reached the WebSocket gateway")
		})
	}
}

// TestTerminalOTPUserNeedsSecureSession keeps the builtin rule: an OTP user
// must present a verified secure session before the terminal is proxied or
// dispatched. The verified request then reaches the artifact gateway.
func TestTerminalOTPUserNeedsSecureSession(t *testing.T) {
	setupTerminalExternalization(t)
	otp := &model.User{
		Model:     model.Model{ID: 2},
		Name:      "terminal-otp",
		Status:    true,
		OTPSecret: []byte("otp-enabled"),
	}
	require.NoError(t, model.UseDB().Create(otp).Error)
	payload, err := internaluser.GenerateJWT(otp)
	require.NoError(t, err)
	token := base64QueryToken(payload.Token)

	withoutSession := serveTerminalWebSocket(t, newWebSocketUpgradeRequest(
		"/api/pty?token="+token, "http://example.com"))
	require.Equal(t, http.StatusUnauthorized, withoutSession.Code, withoutSession.Body.String())
	require.False(t, withoutSession.hijacked, "a request without a secure session reached the gateway")

	secureSession := internaluser.SetSecureSessionID(otp.ID)
	verified := serveTerminalWebSocket(t, newWebSocketUpgradeRequest(
		"/api/pty?token="+token+"&X-Secure-Session-ID="+secureSession, "http://example.com"))
	require.True(t, verified.hijacked,
		"the verified secure session never reached the WebSocket gateway (status %d: %s)",
		verified.Code, verified.Body.String())
}

// TestTerminalRejectsServiceToken keeps the builtin rule: a service token must
// never open an interactive terminal.
func TestTerminalRejectsServiceToken(t *testing.T) {
	env := setupTerminalExternalization(t)
	_, serviceToken, err := internalmcp.CreateServiceToken(
		"terminal-writer", []string{model.APITokenScopeWrite}, nil, env.user.ID,
	)
	require.NoError(t, err)

	request := newWebSocketUpgradeRequest("/api/pty", "http://example.com")
	request.Header.Set("Authorization", "Bearer "+serviceToken)
	recorder := serveTerminalWebSocket(t, request)
	require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
	require.False(t, recorder.hijacked, "a service token reached the WebSocket gateway")
}

// TestTerminalRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core agent proxy, while a local full core and a full
// node keep dispatching to the terminal artifact. The artifact handler never
// runs for a runtime node.
func TestTerminalRouteHandlerSelectsWhoServes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalDemo := settings.NodeSettings.Demo
	t.Cleanup(func() { settings.NodeSettings.Demo = originalDemo })
	settings.NodeSettings.Demo = false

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
			handler := terminalRouteHandler(
				func(*gin.Context) { runtimeServed = true },
				func(*gin.Context) { artifactServed = true },
			)
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest(http.MethodGet, "/api/pty", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// TestTerminalRouteHandlerRejectsDemoBeforeArtifact keeps the pre-upgrade demo
// refusal. The artifact gateway upgrades before the module can refuse, so the
// controller must answer first or the browser sees an opaque close.
func TestTerminalRouteHandlerRejectsDemoBeforeArtifact(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalDemo := settings.NodeSettings.Demo
	t.Cleanup(func() { settings.NodeSettings.Demo = originalDemo })
	settings.NodeSettings.Demo = true

	runtimeServed, artifactServed := false, false
	handler := terminalRouteHandler(
		func(*gin.Context) { runtimeServed = true },
		func(*gin.Context) { artifactServed = true },
	)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/pty", nil)
	handler(context)

	require.False(t, runtimeServed, "demo mode proxied a runtime terminal")
	require.False(t, artifactServed, "demo mode dispatched the terminal artifact")
	require.Contains(t, recorder.Body.String(), "disabled in demo mode")
}

// TestTerminalRuntimeNodeUsesCoreProxy proves a runtime node is served by the
// core agent proxy instead of the artifact. The test agent has no credential,
// so the proxy fails with 502 before the upgrade; an artifact dispatch would
// instead hijack the connection.
func TestTerminalRuntimeNodeUsesCoreProxy(t *testing.T) {
	env := setupTerminalExternalization(t)
	node := createRuntimeNode(t)

	request := newWebSocketUpgradeRequest("/api/pty?token="+env.queryToken, "http://example.com")
	request.Header.Set("X-Node-ID", strconv.FormatUint(node.ID, 10))
	recorder := serveTerminalWebSocket(t, request)
	require.False(t, recorder.hijacked, "a runtime PTY request reached the artifact gateway")
	require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "message")
}

// TestTerminalArtifactServesThePtyWebSocket exercises the local WebSocket
// gateway end to end: the core upgrades, the artifact starts the shell named by
// TerminalSettings.StartCmd and its raw output reaches the browser. The custom
// shell marker proves the installer's SHELL export reached the process, and the
// second marker is printed without a trailing newline so a line-framed relay
// would not deliver it.
func TestTerminalArtifactServesThePtyWebSocket(t *testing.T) {
	env := setupTerminalExternalization(t)

	shell := filepath.Join(t.TempDir(), "terminal-test-shell")
	require.NoError(t, os.WriteFile(shell,
		[]byte("#!/bin/sh\nprintf 'terminal-shell-marker\\n'\nexec /bin/sh\n"), 0o755))
	settings.TerminalSettings.StartCmd = shell
	InstallArtifactModule(t, "terminal-controller")

	server := httptest.NewServer(func() http.Handler {
		cosyRouter.Init()
		InitRouter()
		return cosyRouter.GetEngine()
	}())
	t.Cleanup(server.Close)

	dialer := websocket.DefaultDialer
	conn, response, err := dialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/api/pty?token="+env.queryToken,
		http.Header{"Origin": {server.URL}},
	)
	require.NoError(t, err)
	if response != nil {
		t.Cleanup(func() { _ = response.Body.Close() })
	}
	defer conn.Close()

	readUntil := func(marker string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		var seen strings.Builder
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			_, payload, readErr := conn.ReadMessage()
			if readErr != nil {
				t.Fatalf("terminal output never contained %q: %v (seen %q)", marker, readErr, seen.String())
			}
			seen.Write(payload)
			if strings.Contains(seen.String(), marker) {
				return
			}
		}
		t.Fatalf("terminal output never contained %q (seen %q)", marker, seen.String())
	}

	// The manifest environment must have started the configured shell.
	readUntil("terminal-shell-marker")

	// The echoed command does not contain the marker contiguously, so only the
	// shell output can satisfy the wait.
	require.NoError(t, conn.WriteJSON(map[string]any{
		"Type": 1, "Data": "printf 'raw-terminal-%sok' terminal-\r",
	}))
	readUntil("raw-terminal-terminal-ok")

	require.NoError(t, conn.WriteJSON(map[string]any{
		"Type": 2, "Data": map[string]uint16{"Cols": 100, "Rows": 30},
	}))
	require.NoError(t, conn.WriteJSON(map[string]any{
		"Type": 1, "Data": "echo after-resize\r",
	}))
	readUntil("after-resize")
}

// TestTerminalModuleIsListedAsAnExternalModule checks that the Plugin Host
// registry reports the terminal artifact instead of a builtin and that the
// terminal page is attributed to it.
func TestTerminalModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupTerminalExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "terminal", module.Manifest().Name, "terminal is still compiled into the core")
	}

	response := terminalRequest(t, http.MethodGet, "/api/plugins", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name         string   `json:"name"`
				Builtin      bool     `json:"builtin"`
				Runtime      string   `json:"runtime"`
				Permissions  []string `json:"permissions"`
				Features     []string `json:"features"`
				Provides     []string `json:"provides"`
				Capabilities []string `json:"capabilities"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	found := false
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "terminal" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "terminal is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Equal(t, "duplex", plugin.Manifest.Runtime)
		require.Contains(t, plugin.Manifest.Permissions, "websocket")
		require.Contains(t, plugin.Manifest.Permissions, "secrets")
		require.Contains(t, plugin.Manifest.Permissions, "ui")
		require.Equal(t, []string{"terminal"}, plugin.Manifest.Features)
		require.Equal(t, []string{"terminal"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"auth"}, plugin.Manifest.Capabilities)
	}
	require.True(t, found, "the terminal artifact is not registered")

	page, found := terminalNavigation(t, env.token)
	require.True(t, found, "the terminal page is not attributed to the terminal artifact")
	require.Equal(t, "terminal", page.Module)
	require.True(t, page.Enabled)
}

// TestTerminalModuleLifecycle covers disable, enable, remove, purge and
// reinstall. A missing artifact is a 404 before the upgrade, not a fallback to
// a compiled handler.
func TestTerminalModuleLifecycle(t *testing.T) {
	env := setupTerminalExternalization(t)
	handshake := func() *hijackableRecorder {
		return serveTerminalWebSocket(t, newWebSocketUpgradeRequest(
			"/api/pty?token="+env.queryToken, "http://example.com"))
	}
	require.True(t, handshake().hijacked)

	response := terminalRequest(t, http.MethodPost, "/api/plugins/terminal/disable", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	disabled := handshake()
	require.False(t, disabled.hijacked, "a disabled terminal module still reached the gateway")
	require.Equal(t, http.StatusNotFound, disabled.Code, disabled.Body.String())
	page, found := terminalNavigation(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled terminal module must hide the terminal page")

	response = terminalRequest(t, http.MethodPost, "/api/plugins/terminal/enable", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.True(t, handshake().hijacked)

	response = terminalRequest(t, http.MethodDelete, "/api/plugins/terminal", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	removed := handshake()
	require.False(t, removed.hijacked, "a removed terminal module still reached the gateway")
	require.Equal(t, http.StatusNotFound, removed.Code, removed.Body.String())
	_, found = terminalNavigation(t, env.token)
	require.False(t, found, "removing the terminal module must hide the terminal page")

	InstallArtifactModule(t, "terminal-controller")
	require.True(t, handshake().hijacked)

	response = terminalRequest(t, http.MethodDelete, "/api/plugins/terminal?purge=true", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, handshake().Code)

	InstallArtifactModule(t, "terminal-controller")
	require.True(t, handshake().hijacked)
}

// base64QueryToken mirrors the browser: a WebSocket handshake carries the long
// JWT URL-safe base64 encoded.
func base64QueryToken(token string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(token))
}
