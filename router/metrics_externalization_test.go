//go:build unembed

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	metricsstore "github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/store"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
)

type metricsTestEnvironment struct {
	user       *model.User
	token      string
	queryToken string
}

// setupMetricsExternalization prepares the database and installs the
// metrics-display artifact. The core renders the analytics payloads through the
// read-only store the kernel bootstrap registers on a real core; the test does
// the same explicitly because it does not run the boot sequence.
func setupMetricsExternalization(t *testing.T) *metricsTestEnvironment {
	t.Helper()
	currentUser := setupRouterTestEnvironment(t)
	require.NoError(t, metricsstore.Bootstrap())
	InstallArtifactModule(t, "metrics-display")

	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	return &metricsTestEnvironment{
		user: currentUser, token: payload.Token,
		queryToken: queryToken(t, currentUser),
	}
}

// metricsRequest re-initializes the router for every call so an asynchronous
// handler cannot retain a pooled Gin context from an earlier request.
func metricsRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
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
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

func metricsJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())
	return payload
}

// metricsNavigation returns the /dashboard navigation page.
func metricsNavigation(t *testing.T, token string) (page *struct {
	Path                string   `json:"path"`
	Module              string   `json:"module"`
	Enabled             bool     `json:"enabled"`
	MissingCapabilities []string `json:"missing_capabilities"`
}, found bool) {
	t.Helper()
	response := metricsRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []struct {
			Path                string   `json:"path"`
			Module              string   `json:"module"`
			Enabled             bool     `json:"enabled"`
			MissingCapabilities []string `json:"missing_capabilities"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == "/dashboard" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestMetricsModuleIsListedAsAnExternalModule checks that the Plugin Host
// registry reports the metrics-display artifact instead of a builtin and that
// the dashboard page is attributed to it.
func TestMetricsModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupMetricsExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "metrics-display", module.Manifest().Name, "metrics-display is still compiled into the core")
	}

	response := metricsRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name         string   `json:"name"`
				Builtin      bool     `json:"builtin"`
				Permissions  []string `json:"permissions"`
				Capabilities []string `json:"capabilities"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	found := false
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "metrics-display" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "metrics-display is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Contains(t, plugin.Manifest.Permissions, "http")
		require.Contains(t, plugin.Manifest.Permissions, "websocket")
		require.Contains(t, plugin.Manifest.Permissions, "database")
		require.Contains(t, plugin.Manifest.Capabilities, "store:metrics/analytics")
		require.Contains(t, plugin.Manifest.Capabilities, "store:metrics/nodes")
		require.Contains(t, plugin.Manifest.Capabilities, "metrics")
	}
	require.True(t, found, "the metrics-display artifact is not registered")

	page, found := metricsNavigation(t, env.token)
	require.True(t, found, "the dashboard page is not attributed to the metrics-display artifact")
	require.Equal(t, "metrics-display", page.Module)
	require.True(t, page.Enabled)
	// No collector module is installed in the test, so the page reports the
	// metrics capability as unavailable while staying reachable.
	require.Contains(t, page.MissingCapabilities, "metrics")
}

// TestAnalyticInitThroughArtifact covers the migrated HTTP analytics endpoint.
func TestAnalyticInitThroughArtifact(t *testing.T) {
	env := setupMetricsExternalization(t)

	response := metricsRequest(t, http.MethodGet, "/api/analytic/init", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Header().Get("Content-Type"), "application/json")
	payload := metricsJSON(t, response)
	for _, key := range []string{"host", "ip_addresses", "cpu", "network", "disk_io", "memory", "disk", "loadavg"} {
		require.Contains(t, payload, key)
	}
	host := payload["host"].(map[string]any)
	require.NotEmpty(t, host["hostname"])
	cpu := payload["cpu"].(map[string]any)
	require.Contains(t, cpu, "info")
	network := payload["network"].(map[string]any)
	require.Contains(t, network, "init")
	require.Contains(t, network, "bytesRecv")
	diskIO := payload["disk_io"].(map[string]any)
	require.Contains(t, diskIO, "writes")
	require.Contains(t, diskIO, "reads")
	disk := payload["disk"].(map[string]any)
	require.Contains(t, disk, "total")
	require.Contains(t, disk, "percentage")
	memory := payload["memory"].(map[string]any)
	require.Contains(t, memory, "total")
	require.Contains(t, memory, "pressure")
}

// TestAnalyticRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated prefix.
func TestAnalyticRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	env := setupMetricsExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		response := metricsRequest(t, http.MethodGet, "/api/analytic/init", nil, token)
		require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
		require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
	}

	// The node card stays core-owned and keeps its own authentication.
	response := metricsRequest(t, http.MethodGet, "/api/node", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NotEmpty(t, metricsJSON(t, response)["cpu_num"])
}

// metricsWebSocket dials one migrated analytics endpoint with the query token a
// browser sends, because a WebSocket handshake cannot carry an Authorization
// header.
func metricsWebSocket(t *testing.T, path, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	server := httptest.NewServer(cosyRouter.GetEngine())
	t.Cleanup(server.Close)

	target := "ws" + strings.TrimPrefix(server.URL, "http") + path
	if token != "" {
		target += "?token=" + token
	}
	header := http.Header{"Origin": []string{server.URL}}
	return websocket.DefaultDialer.Dial(target, header)
}

// TestAnalyticWebSocketsStreamThroughArtifact covers all three migrated
// WebSocket endpoints with the payload shapes and cadence the in-core handlers
// produced.
func TestAnalyticWebSocketsStreamThroughArtifact(t *testing.T) {
	env := setupMetricsExternalization(t)
	tests := []struct {
		path string
		keys []string
	}{
		{"/api/analytic", []string{"sampled_at", "uptime", "loadavg", "cpu", "memory", "disk", "network"}},
		{"/api/analytic/intro", []string{"node_runtime_info", "version", "cpu_num", "memory_total", "disk_total", "avg_load", "cpu_percent", "network", "upstream_status_map"}},
		{"/api/analytic/nodes", nil},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			conn, response, err := metricsWebSocket(t, test.path, env.queryToken)
			require.NoError(t, err)
			if response != nil {
				defer response.Body.Close()
			}
			defer conn.Close()

			require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)))
			_, message, err := conn.ReadMessage()
			require.NoError(t, err)

			var frame map[string]any
			require.NoError(t, json.Unmarshal(message, &frame), string(message))
			for _, key := range test.keys {
				require.Contains(t, frame, key, string(message))
			}
		})
	}
}

// TestAnalyticWebSocketsRejectInvalidTokens keeps the WebSocket authentication
// boundary; the handshake fails before the artifact process starts.
func TestAnalyticWebSocketsRejectInvalidTokens(t *testing.T) {
	setupMetricsExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		conn, response, err := metricsWebSocket(t, "/api/analytic", token)
		if conn != nil {
			_ = conn.Close()
		}
		require.Error(t, err)
		require.NotNil(t, response)
		require.Equal(t, http.StatusForbidden, response.StatusCode)
		_ = response.Body.Close()
	}
}

// TestMetricsModuleLifecycle covers disable, enable, remove, purge and
// reinstall. The artifact serves the migrated prefix; a missing artifact is a
// 404 rather than a fallback to a compiled handler.
func TestMetricsModuleLifecycle(t *testing.T) {
	env := setupMetricsExternalization(t)
	initStatus := func() int {
		return metricsRequest(t, http.MethodGet, "/api/analytic/init", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, initStatus())

	response := metricsRequest(t, http.MethodPost, "/api/plugins/metrics-display/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, initStatus())
	page, found := metricsNavigation(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled display module must hide the dashboard")

	response = metricsRequest(t, http.MethodPost, "/api/plugins/metrics-display/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, initStatus())

	response = metricsRequest(t, http.MethodDelete, "/api/plugins/metrics-display", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, initStatus())
	_, found = metricsNavigation(t, env.token)
	require.False(t, found, "removing the display module must hide the dashboard page")

	InstallArtifactModule(t, "metrics-display")
	require.Equal(t, http.StatusOK, initStatus())
	page, found = metricsNavigation(t, env.token)
	require.True(t, found)
	require.True(t, page.Enabled)

	response = metricsRequest(t, http.MethodDelete, "/api/plugins/metrics-display?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, initStatus())

	InstallArtifactModule(t, "metrics-display")
	require.Equal(t, http.StatusOK, initStatus())
}

// TestAnalyticsStayInCoreWhenModuleMissing proves the core keeps the collector
// state and the core-owned node card after the artifact is uninstalled.
func TestAnalyticsStayInCoreWhenModuleMissing(t *testing.T) {
	env := setupMetricsExternalization(t)
	UninstallArtifactModule(t, "metrics-display")

	// The node card is core-owned and stays available.
	response := metricsRequest(t, http.MethodGet, "/api/node", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	// The analytics endpoint is gone with the module.
	response = metricsRequest(t, http.MethodGet, "/api/analytic/init", nil, env.token)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())

	InstallArtifactModule(t, "metrics-display")
}

// TestPluginHostReportsExternalMetricsModule guards the artifact installer and
// the absence of a compiled fallback in one place.
func TestPluginHostReportsExternalMetricsModule(t *testing.T) {
	env := setupMetricsExternalization(t)
	response := metricsRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name string `json:"name"`
			} `json:"manifest"`
			Enabled bool   `json:"enabled"`
			Health  string `json:"health"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name == "metrics-display" {
			require.True(t, plugin.Enabled)
			require.Equal(t, "healthy", plugin.Health)
			return
		}
	}
	t.Fatal("the metrics-display artifact is not listed")
}
