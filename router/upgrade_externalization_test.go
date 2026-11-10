//go:build unembed

package router

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	upgrademodule "github.com/0xJacky/Nginx-UI/internal/modules/upgrade"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// createRuntimeNode stores a minimal-agent node. It has no credential, so any
// agent call fails fast instead of reaching the network.
func createRuntimeNode(t *testing.T) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:    "runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)
	return node
}

// upgradeTestEnvironment bundles the database, the artifact and the temporary
// configuration file the upgrade artifact reads.
type upgradeTestEnvironment struct {
	user     *model.User
	token    string
	confPath string
}

const upgradeTestReleaseTag = "v9.9.9"

// The upgrade artifact process outlives one test, so every upgrade test uses
// the same configuration path and the same release proxy. Changing the path
// would make the installer replace the running artifact on every request.
var (
	upgradeFixtureOnce  sync.Once
	upgradeFixtureConf  string
	upgradeFixtureProxy string
	upgradeFixtureErr   error
)

// setupUpgradeExternalization prepares the database, points the settings
// package at the shared app.ini and installs the upgrade artifact.
//
// The release endpoint is exercised against a local HTTP proxy that tunnels to
// a TLS server, because the artifact calls version.GetRelease in its own
// process. No test reaches the real release API.
func setupUpgradeExternalization(t *testing.T) *upgradeTestEnvironment {
	t.Helper()
	confPath := upgradeArtifactFixture(t)
	writeUpgradeSettings(t, confPath, "stable")

	originalConfPath := cSettings.ConfPath
	originalChannel := settings.NodeSettings.UpgradeChannel
	originalHTTPProxy := settings.HTTPSettings.HTTPProxy
	originalSkipVerify := settings.HTTPSettings.InsecureSkipVerify
	originalDemo := settings.NodeSettings.Demo
	t.Cleanup(func() {
		cSettings.ConfPath = originalConfPath
		settings.NodeSettings.UpgradeChannel = originalChannel
		settings.HTTPSettings.HTTPProxy = originalHTTPProxy
		settings.HTTPSettings.InsecureSkipVerify = originalSkipVerify
		settings.NodeSettings.Demo = originalDemo
	})
	cSettings.ConfPath = confPath
	settings.NodeSettings.Demo = false

	currentUser := setupRouterTestEnvironment(t)
	InstallArtifactModule(t, "upgrade")

	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	return &upgradeTestEnvironment{
		user: currentUser, token: payload.Token, confPath: confPath,
	}
}

// upgradeArtifactFixture starts the release proxy and writes the shared
// app.ini once for the whole package.
func upgradeArtifactFixture(t *testing.T) string {
	t.Helper()
	upgradeFixtureOnce.Do(func() {
		upgradeFixtureProxy = startUpgradeReleaseProxy(fmt.Sprintf(`{
			"tag_name": %q, "name": %q,
			"published_at": "2026-01-02T03:04:05Z", "body": "notes",
			"prerelease": false, "html_url": "https://example.com/%s",
			"assets": []
		}`, upgradeTestReleaseTag, upgradeTestReleaseTag, upgradeTestReleaseTag))
		dir, err := os.MkdirTemp("", "nginx-ui-upgrade-config-")
		if err != nil {
			upgradeFixtureErr = err
			return
		}
		upgradeFixtureConf = filepath.Join(dir, "app.ini")
		upgradeFixtureErr = writeUpgradeConf(upgradeFixtureConf, "stable")
	})
	require.NoError(t, upgradeFixtureErr)
	return upgradeFixtureConf
}

func writeUpgradeSettings(t *testing.T, path, channel string) {
	t.Helper()
	require.NoError(t, writeUpgradeConf(path, channel))
}

func writeUpgradeConf(path, channel string) error {
	conf := fmt.Sprintf("[server]\nPort = 9000\n\n[http]\nHTTPProxy = %s\nInsecureSkipVerify = true\n\n[node]\nName = Local\nUpgradeChannel = %s\n", upgradeFixtureProxy, channel)
	return os.WriteFile(path, []byte(conf), 0o644)
}

// startUpgradeReleaseProxy starts a CONNECT proxy for the release API. The
// artifact is a separate process, so the only injection point is the HTTP
// proxy setting in the configuration file it reads.
func startUpgradeReleaseProxy(payload string) string {
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, payload)
	}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		upgradeFixtureErr = err
		return ""
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go tunnelUpgradeReleaseProxy(client, backend.Listener.Addr().String())
		}
	}()
	return "http://" + listener.Addr().String()
}

func tunnelUpgradeReleaseProxy(client net.Conn, target string) {
	defer client.Close()
	reader := bufio.NewReader(client)
	request, err := http.ReadRequest(reader)
	if err != nil || request.Method != http.MethodConnect {
		return
	}
	_ = request.Body.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	upstream, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer upstream.Close()
	go func() {
		_, _ = io.Copy(upstream, reader)
	}()
	_, _ = io.Copy(client, upstream)
}

// upgradeRequest re-initializes the router for every call so an asynchronous
// handler cannot retain a pooled Gin context from an earlier request.
func upgradeRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return upgradeNodeRequest(t, method, path, body, token, 0)
}

func upgradeNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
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
	if nodeID != 0 {
		request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

func upgradeJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())
	return payload
}

// upgradeRouteHandler returns the last handler name Gin registered for a
// route, or an empty string when the route is absent.
func upgradeRouteHandler(t *testing.T, method, path string) string {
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

// TestUpgradeModuleIsListedAsAnExternalModule checks the manifest and that no
// compiled upgrade builtin remains.
func TestUpgradeModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupUpgradeExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "upgrade", module.Manifest().Name, "upgrade is still compiled into the core")
	}

	response := upgradeRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name         string   `json:"name"`
				Builtin      bool     `json:"builtin"`
				Permissions  []string `json:"permissions"`
				Provides     []string `json:"provides"`
				Pages        []string `json:"pages"`
				LegacyRoutes []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "upgrade" {
			continue
		}
		require.False(t, plugin.Manifest.Builtin, "upgrade is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Equal(t, []string{"http"}, plugin.Manifest.Permissions)
		require.Equal(t, []string{"upgrade"}, plugin.Manifest.Provides)
		require.Len(t, plugin.Manifest.LegacyRoutes, 1)
		require.Equal(t, "/api/upgrade", plugin.Manifest.LegacyRoutes[0].Prefix)
		return
	}
	t.Fatal("the upgrade artifact is not listed")
}

// TestUpgradeCurrentThroughArtifact covers the running version payload and the
// no-store header the builtin handler set.
func TestUpgradeCurrentThroughArtifact(t *testing.T) {
	env := setupUpgradeExternalization(t)
	var instanceID string
	for range 2 {
		response := upgradeRequest(t, http.MethodGet, "/api/upgrade/current", nil, env.token)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
		payload := upgradeJSON(t, response)
		require.Equal(t, version.GetVersionInfo().Version, payload["version"])
		require.Equal(t, float64(version.GetVersionInfo().BuildId), payload["build_id"])
		require.Equal(t, version.GetVersionInfo().ShortHash, payload["short_hash"])
		require.Equal(t, upgrademodule.InstanceID(), payload["instance_id"])
		if instanceID == "" {
			instanceID = payload["instance_id"].(string)
		}
		require.Equal(t, instanceID, payload["instance_id"])
	}
}

// TestUpgradeReleaseThroughArtifact reaches the release lookup through the
// local proxy; no external network call is made.
func TestUpgradeReleaseThroughArtifact(t *testing.T) {
	env := setupUpgradeExternalization(t)
	response := upgradeRequest(t, http.MethodGet, "/api/upgrade/release?channel=stable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	payload := upgradeJSON(t, response)
	require.Equal(t, upgradeTestReleaseTag, payload["tag_name"])
	require.Equal(t, "linux", payload["os"])
	require.Equal(t, "amd64", payload["arch"])
	require.Contains(t, payload, "cur_version")
	require.Contains(t, payload, "in_docker")
}

// TestUpgradeChannelRoundTrip covers reading and persisting the channel. The
// artifact must write the same app.ini section the core reads.
func TestUpgradeChannelRoundTrip(t *testing.T) {
	env := setupUpgradeExternalization(t)

	response := upgradeRequest(t, http.MethodGet, "/api/upgrade/channel", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "stable", upgradeJSON(t, response)["channel"])

	response = upgradeRequest(t, http.MethodPost, "/api/upgrade/channel", []byte(`{"channel":"prerelease"}`), env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "prerelease", upgradeJSON(t, response)["channel"])

	raw, err := os.ReadFile(env.confPath)
	require.NoError(t, err)
	require.Contains(t, string(raw), "UpgradeChannel")
	require.Contains(t, string(raw), "prerelease")

	response = upgradeRequest(t, http.MethodGet, "/api/upgrade/channel", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "prerelease", upgradeJSON(t, response)["channel"])

	response = upgradeRequest(t, http.MethodPost, "/api/upgrade/channel", []byte(`{"channel":"nightly"}`), env.token)
	require.Equal(t, http.StatusNotAcceptable, response.Code, response.Body.String())
	require.Equal(t, "validate", upgradeJSON(t, response)["scope"])
}

// TestUpgradeRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated HTTP artifact.
func TestUpgradeRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupUpgradeExternalization(t)
	for _, path := range []string{"/api/upgrade/current", "/api/upgrade/channel", "/api/upgrade/release"} {
		for _, token := range []string{"", "not-a-valid-credential"} {
			response := upgradeRequest(t, http.MethodGet, path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
	response := upgradeRequest(t, http.MethodPost, "/api/upgrade/channel", []byte(`{"channel":"dev"}`), "")
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

// TestUpgradeRoutesKeepRuntimeNodeConflict proves a runtime node keeps the
// pre-migration refusal instead of reaching the artifact or the node host.
func TestUpgradeRoutesKeepRuntimeNodeConflict(t *testing.T) {
	env := setupUpgradeExternalization(t)
	node := createRuntimeNode(t)
	for _, request := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodGet, "/api/upgrade/release", nil},
		{http.MethodGet, "/api/upgrade/current", nil},
		{http.MethodGet, "/api/upgrade/channel", nil},
		{http.MethodPost, "/api/upgrade/channel", []byte(`{"channel":"dev"}`)},
	} {
		response := upgradeNodeRequest(t, request.method, request.path, request.body, env.token, node.ID)
		require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
		payload := upgradeJSON(t, response)
		require.Equal(t, "this feature is not available on a runtime node", payload["message"])
	}
}

// TestUpgradePerformWebSocketStaysCoreOwned pins the route and the handler.
// The upgrade itself runs internal/upgrader in this process, so the artifact
// must never serve it.
func TestUpgradePerformWebSocketStaysCoreOwned(t *testing.T) {
	env := setupUpgradeExternalization(t)
	handler := upgradeRouteHandler(t, http.MethodGet, "/api/upgrade/perform")
	require.Contains(t, handler, "PerformCoreUpgrade", "the upgrade execution route is not core-owned")
	require.NotContains(t, handler, "DispatchLegacyWS", "the upgrade execution route was handed to the artifact")

	// A plain HTTP request reaches the core handler, fails the WebSocket
	// upgrade and answers 400; a missing route would answer 404.
	response := upgradeRequest(t, http.MethodGet, "/api/upgrade/perform", nil, env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "module route not found")
}

// TestUpgradeModuleLifecycle covers disable, reinstall, remove, artifact file
// removal and the post-removal 404 while the WebSocket execution route stays
// core-owned.
func TestUpgradeModuleLifecycle(t *testing.T) {
	env := setupUpgradeExternalization(t)
	currentStatus := func() int {
		return upgradeRequest(t, http.MethodGet, "/api/upgrade/current", nil, env.token).Code
	}
	installedEntry := filepath.Join(artifactModulesDir(t), "plugins", "upgrade", "1.0.0", "nginx-upgrade-module")
	require.FileExists(t, installedEntry)
	require.Equal(t, http.StatusOK, currentStatus())

	response := upgradeRequest(t, http.MethodPost, "/api/plugins/upgrade/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, currentStatus())
	require.FileExists(t, installedEntry, "disabling a module must keep its artifact")

	InstallArtifactModule(t, "upgrade")
	require.Equal(t, http.StatusOK, currentStatus())

	response = upgradeRequest(t, http.MethodDelete, "/api/plugins/upgrade", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, currentStatus())
	_, err := os.Stat(installedEntry)
	require.True(t, os.IsNotExist(err), "removing the module must delete the installed artifact: %v", err)
	require.NoDirExists(t, filepath.Join(artifactModulesDir(t), "plugins", "upgrade"))

	// The WebSocket execution route stays registered and core-owned after the
	// artifact is gone.
	handler := upgradeRouteHandler(t, http.MethodGet, "/api/upgrade/perform")
	require.Contains(t, handler, "PerformCoreUpgrade")
	response = upgradeRequest(t, http.MethodGet, "/api/upgrade/perform", nil, env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())

	InstallArtifactModule(t, "upgrade")
	require.Equal(t, http.StatusOK, currentStatus())

	response = upgradeRequest(t, http.MethodDelete, "/api/plugins/upgrade?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, currentStatus())
	require.NoDirExists(t, filepath.Join(artifactModulesDir(t), "plugins", "upgrade"))
}

// TestUpgradeMissingConfigPathAnswersServiceUnavailable covers the installer's
// config path export and the artifact guard for a missing path.
func TestUpgradeMissingConfigPathAnswersServiceUnavailable(t *testing.T) {
	env := setupUpgradeExternalization(t)
	require.Equal(t, http.StatusOK, upgradeRequest(t, http.MethodGet, "/api/upgrade/current", nil, env.token).Code)

	originalConfPath := cSettings.ConfPath
	cSettings.ConfPath = ""
	InstallArtifactModule(t, "upgrade")
	t.Cleanup(func() {
		cSettings.ConfPath = originalConfPath
		InstallArtifactModule(t, "upgrade")
	})

	response := upgradeRequest(t, http.MethodGet, "/api/upgrade/channel", nil, env.token)
	require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "NGINX_UI_CONFIG_PATH")
}

// TestUpgradeNavigationReportsTheArtifactPage checks the page ownership comes
// from the artifact registry.
func TestUpgradeNavigationReportsTheArtifactPage(t *testing.T) {
	env := setupUpgradeExternalization(t)
	response := upgradeRequest(t, http.MethodGet, "/api/modules/navigation", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []struct {
			Path    string `json:"path"`
			Module  string `json:"module"`
			Enabled bool   `json:"enabled"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for _, page := range payload.Pages {
		if page.Path == "/system/upgrade" {
			require.Equal(t, "upgrade", page.Module)
			require.True(t, page.Enabled)
			return
		}
	}
	t.Fatal("the upgrade page is not attributed to the artifact")
}

// Ensure the JSON content type the builtin produced is preserved.
func TestUpgradeResponsesUseJSONContentType(t *testing.T) {
	env := setupUpgradeExternalization(t)
	response := upgradeRequest(t, http.MethodGet, "/api/upgrade/channel", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Header().Get("Content-Type"), "application/json")
}
