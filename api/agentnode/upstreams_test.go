package agentnode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// apiFakeAgent serves the agent primitives the upstream handlers use and
// records what it received.
type apiFakeAgent struct {
	mu           sync.Mutex
	files        map[string]string
	probeResults map[string]agentnode.ProbeResult
	applyStatus  int
	applyBody    string
	// dropApply closes the connection without answering, which is what a node
	// that died mid-write looks like to the controller.
	dropApply bool
	applies   []agentnode.ApplyRequest
}

func (f *apiFakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/agent/sites":
		withContent := r.URL.Query().Get("with_content") == "1"
		data := make([]map[string]any, 0)
		f.mu.Lock()
		for rel, content := range f.files {
			if !strings.HasPrefix(rel, "sites-available/") {
				continue
			}
			name := strings.TrimPrefix(rel, "sites-available/")
			entry := map[string]any{
				"name":           name,
				"available_path": "/srv/nginx/" + rel,
				"size":           len(content),
				"status":         "enabled",
				"enabled_kind":   "symlink",
			}
			if withContent {
				entry["content"] = content
			} else {
				entry["content_omitted"] = true
			}
			data = append(data, entry)
		}
		f.mu.Unlock()
		writeTestJSON(w, map[string]any{"conf_dir": "/srv/nginx", "data": data})
	case "/api/configs":
		dir := strings.TrimPrefix(r.URL.Query().Get("dir"), "/")
		data := make([]map[string]any, 0)
		f.mu.Lock()
		for rel := range f.files {
			if strings.HasPrefix(rel, dir+"/") && strings.Count(rel, "/") == 1 {
				data = append(data, map[string]any{
					"name":   strings.TrimPrefix(rel, dir+"/"),
					"is_dir": false,
				})
			}
		}
		f.mu.Unlock()
		writeTestJSON(w, map[string]any{"data": data})
	case "/api/config":
		rel := strings.TrimPrefix(r.URL.Query().Get("path"), "/")
		f.mu.Lock()
		content, ok := f.files[rel]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeTestJSON(w, map[string]any{"content": content, "filepath": "/srv/nginx/" + rel})
	case "/api/agent/files/apply":
		var req agentnode.ApplyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.applies = append(f.applies, req)
		status, body, drop := f.applyStatus, f.applyBody, f.dropApply
		f.mu.Unlock()
		if drop {
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		writeTestJSON(w, agentnode.ApplyResult{Changed: true})
	case "/api/agent/probe":
		var req struct {
			Sockets []string `json:"sockets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		results := make(map[string]agentnode.ProbeResult, len(req.Sockets))
		f.mu.Lock()
		for _, socket := range req.Sockets {
			if result, ok := f.probeResults[socket]; ok {
				results[socket] = result
			}
		}
		f.mu.Unlock()
		writeTestJSON(w, map[string]any{"results": results})
	default:
		http.NotFound(w, r)
	}
}

func writeTestJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// setupAgentAPITest returns a node pointing at a fake agent that serves files.
func setupAgentAPITest(t *testing.T, files map[string]string) (*model.Node, *apiFakeAgent, *httptest.Server) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalCrypto := settings.CryptoSettings.Secret
	originalNodeSecret := settings.NodeSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "agentnode-upstream-api-root"
	settings.NodeSettings.Secret = "agentnode-upstream-api-node"
	settings.NodeSettings.InstanceID = "44444444-4444-4444-8444-444444444444"
	agentnode.ResetInfoCache()
	agentnode.ResetAvailabilityCache()
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.Secret = originalNodeSecret
		settings.NodeSettings.InstanceID = originalInstanceID
		agentnode.ResetInfoCache()
		agentnode.ResetAvailabilityCache()
		model.Use(nil)
	})

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}, &model.AgentUpstreamSocket{}))
	model.Use(database)
	query.SetDefault(database)

	agent := &apiFakeAgent{files: files, probeResults: map[string]agentnode.ProbeResult{}}
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)

	node := &model.Node{
		Name:             "agent",
		URL:              server.URL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("agentnode-upstream-api-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)

	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"config", "sites", "files", "probe"},
		ConfDir:       "/srv/nginx",
	})
	return node, agent, server
}

// agentAPIRouter mounts every upstream handler behind a middleware that puts
// the selected node in the context, as the node proxy does before dispatch.
func agentAPIRouter(t *testing.T, node *model.Node) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(agentnode.NodeContextKey, node)
	})
	router.GET("/api/upstreams", handleUpstreamList)
	router.GET("/api/upstreams/:name", handleUpstreamGet)
	router.POST("/api/upstreams", handleUpstreamCreate)
	router.POST("/api/upstreams/:name", handleUpstreamUpdate)
	router.DELETE("/api/upstreams/:name", handleUpstreamDelete)
	router.POST("/api/upstream/preview", handleUpstreamPreview)
	router.POST("/api/upstream/server_state", handleServerState)
	router.POST("/api/upstream/convert", handleConvert)
	router.GET("/api/upstream/availability", handleAvailability)
	router.GET("/api/upstream/availability_ws", handleAvailabilityWS)
	router.GET("/api/upstream/sockets", handleSocketList)
	router.GET("/api/upstream/health_check/status", handleHealthCheckStatus)
	router.PUT("/api/upstream/socket/:socket", handleSocketUpdate)
	t.Cleanup(agentnode.ResetAvailabilityCache)
	return router
}

// apiAgentFiles is the agent configuration the API tests share: one managed
// group referenced by one site, plus a direct proxy target.
func apiAgentFiles() map[string]string {
	return map[string]string{
		"sites-available/luci": `server {
    listen 80;
    location / {
        proxy_pass http://app;
    }
}
`,
		"conf.d/upstream-app.conf": "upstream app {\n    server 127.0.0.1:8080;\n}\n",
	}
}

// doAgentAPI performs a JSON request against router and returns the response.
func doAgentAPI(t *testing.T, router *gin.Engine, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestUpstreamListAPIResponseShape(t *testing.T) {
	node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
	agent.probeResults["127.0.0.1:8080"] = agentnode.ProbeResult{Online: true, Latency: 1.5}
	router := agentAPIRouter(t, node)

	recorder := doAgentAPI(t, router, http.MethodGet, "/api/upstreams", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Data     []map[string]any `json:"data"`
		External []map[string]any `json:"external"`
		Dir      string           `json:"dir"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "/srv/nginx/conf.d", response.Dir)
	require.Len(t, response.Data, 1)
	assert.Equal(t, "app", response.Data[0]["name"])
	assert.Equal(t, "/srv/nginx/conf.d/upstream-app.conf", response.Data[0]["path"])
	references, ok := response.Data[0]["references"].([]any)
	require.True(t, ok)
	require.Len(t, references, 1)
	assert.Empty(t, response.External)
}

func TestUpstreamCreateAPIWritesOneTransaction(t *testing.T) {
	node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
	router := agentAPIRouter(t, node)

	body := `{"name":"fresh","method":"","servers":[{"address":"127.0.0.1:7001","backup":false,"down":false}]}`
	recorder := doAgentAPI(t, router, http.MethodPost, "/api/upstreams", body)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var detail map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &detail))
	assert.Equal(t, "fresh", detail["name"])
	assert.Equal(t, "/srv/nginx/conf.d/upstream-fresh.conf", detail["path"])
	assert.Equal(t, true, detail["zone"], "a create call without zone defaults it to on")

	agent.mu.Lock()
	defer agent.mu.Unlock()
	require.Len(t, agent.applies, 1)
	require.Len(t, agent.applies[0].Ops, 1)
	assert.Equal(t, "write", agent.applies[0].Ops[0].Op)
	assert.Equal(t, "conf.d/upstream-fresh.conf", agent.applies[0].Ops[0].Path)
	assert.Equal(t, "absent", agent.applies[0].Ops[0].IfMatch)
	assert.Equal(t, "reload", agent.applies[0].Apply)
}

func TestUpstreamAPIMapsAgentStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{name: "conflict", status: http.StatusConflict, body: `{"message":"the file was modified concurrently"}`},
		{name: "nginx test failure", status: http.StatusUnprocessableEntity, body: `{"scope":"nginx","code":50000,"message":"nginx error: unexpected end of file"}`},
		{name: "busy", status: http.StatusServiceUnavailable, body: `{"message":"another apply is running"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
			agent.applyStatus = tt.status
			agent.applyBody = tt.body
			router := agentAPIRouter(t, node)

			body := `{"name":"fresh","servers":[{"address":"127.0.0.1:7001"}]}`
			recorder := doAgentAPI(t, router, http.MethodPost, "/api/upstreams", body)
			assert.Equal(t, tt.status, recorder.Code, recorder.Body.String())
			var response map[string]any
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
			assert.NotEmpty(t, response["message"])
			assert.NotContains(t, recorder.Body.String(), "agentnode-upstream-api-secret")
		})
	}
}

func TestUpstreamAPIMapsUnreachableAgent(t *testing.T) {
	node, _, server := setupAgentAPITest(t, apiAgentFiles())
	router := agentAPIRouter(t, node)
	server.Close()

	// A read can be retried by refreshing the page.
	recorder := doAgentAPI(t, router, http.MethodGet, "/api/upstreams", "")
	assert.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
}

func TestUpstreamAPIMapsUnknownWriteOutcome(t *testing.T) {
	node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
	agent.dropApply = true
	router := agentAPIRouter(t, node)

	// The node died while applying: the file may have been written, so the
	// controller reports an unknown outcome instead of a plain failure.
	body := `{"name":"fresh","servers":[{"address":"127.0.0.1:7001"}]}`
	recorder := doAgentAPI(t, router, http.MethodPost, "/api/upstreams", body)
	assert.Equal(t, http.StatusGatewayTimeout, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "outcome is unknown")
}

func TestUpstreamDeleteAPIConflictsWhileReferenced(t *testing.T) {
	node, _, _ := setupAgentAPITest(t, apiAgentFiles())
	router := agentAPIRouter(t, node)

	recorder := doAgentAPI(t, router, http.MethodDelete, "/api/upstreams/app", "")
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "luci")
	assert.Contains(t, recorder.Body.String(), `"code":40903`)
}

func TestUpstreamPreviewAPIIsLocal(t *testing.T) {
	node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
	router := agentAPIRouter(t, node)

	recorder := doAgentAPI(t, router, http.MethodPost, "/api/upstream/preview",
		`{"name":"preview","servers":[{"address":"127.0.0.1:7001"}]}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "upstream-preview.conf", response["file_name"])
	assert.Contains(t, response["content"], "upstream preview {")

	agent.mu.Lock()
	defer agent.mu.Unlock()
	assert.Empty(t, agent.applies, "preview must not touch the agent")
}

func TestAvailabilityAPIResponseShape(t *testing.T) {
	node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
	agent.probeResults["127.0.0.1:8080"] = agentnode.ProbeResult{Online: true, Latency: 2.5}
	router := agentAPIRouter(t, node)

	recorder := doAgentAPI(t, router, http.MethodGet, "/api/upstream/availability", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Results        map[string]upstream.Status `json:"results"`
		Targets        []map[string]any           `json:"targets"`
		LastUpdateTime time.Time                  `json:"last_update_time"`
		TargetCount    int                        `json:"target_count"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Results, 1)
	assert.True(t, response.Results["127.0.0.1:8080"].Online)
	assert.InDelta(t, float32(2.5), response.Results["127.0.0.1:8080"].Latency, 0.001)
	assert.Equal(t, 1, response.TargetCount)
	require.Len(t, response.Targets, 1)
	assert.Equal(t, "127.0.0.1", response.Targets[0]["host"])
	assert.Equal(t, "8080", response.Targets[0]["port"])
	assert.False(t, response.LastUpdateTime.IsZero())
}

func TestAvailabilityWebSocketFirstFrame(t *testing.T) {
	node, agent, _ := setupAgentAPITest(t, apiAgentFiles())
	agent.probeResults["127.0.0.1:8080"] = agentnode.ProbeResult{Online: true, Latency: 1.75}

	// The push loop runs in its own goroutine. The route wrapper reports when
	// the handler has returned, so the cleanup can wait for it before the
	// shared database, settings and cache are torn down.
	exited := make(chan struct{})
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(agentnode.NodeContextKey, node) })
	router.GET("/api/upstream/availability_ws", func(c *gin.Context) {
		defer close(exited)
		handleAvailabilityWS(c)
	})

	// kernel.Context is left nil: the handler treats a nil kernel context as
	// "never cancelled", so the test does not write a global that a serving
	// goroutine reads.
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/upstream/availability_ws"
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": {server.URL}})
	require.NoError(t, err)

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	var frame map[string]upstream.Status
	require.NoError(t, conn.ReadJSON(&frame), "the first frame must arrive without waiting a tick")
	require.Len(t, frame, 1)
	assert.True(t, frame["127.0.0.1:8080"].Online)
	assert.InDelta(t, float32(1.75), frame["127.0.0.1:8080"].Latency, 0.001)

	// Registered last, so it runs first: close the socket, wait until the
	// handler has really returned, and only then let the other cleanups run.
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Error("the availability WebSocket handler did not stop after the client closed")
		}
	})
}

func TestSocketUpdateAPIStoresSwitch(t *testing.T) {
	node, _, _ := setupAgentAPITest(t, apiAgentFiles())
	router := agentAPIRouter(t, node)

	recorder := doAgentAPI(t, router, http.MethodPut, "/api/upstream/socket/127.0.0.1%3A8080", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	enabled, err := agentnode.SocketEnabled(context.Background(), node.ID, "127.0.0.1:8080")
	require.NoError(t, err)
	assert.False(t, enabled)

	recorder = doAgentAPI(t, router, http.MethodGet, "/api/upstream/sockets", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		Data                    []map[string]any `json:"data"`
		GlobalHealthCheckEnable bool             `json:"global_health_check_enabled"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Data, 1)
	assert.Equal(t, false, response.Data[0]["enabled"])
	assert.Equal(t, true, response.GlobalHealthCheckEnable)
}

func TestHealthCheckStatusAPI(t *testing.T) {
	node, _, _ := setupAgentAPITest(t, apiAgentFiles())
	router := agentAPIRouter(t, node)

	previous := *settings.UpstreamCheckSettings
	t.Cleanup(func() { *settings.UpstreamCheckSettings = previous })
	settings.UpstreamCheckSettings.Enabled = false
	settings.UpstreamCheckSettings.IntervalSeconds = 17

	recorder := doAgentAPI(t, router, http.MethodGet, "/api/upstream/health_check/status", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, false, response["enabled"])
	assert.Equal(t, float64(17), response["interval_seconds"])
}

func TestUpstreamRoutesAreRegisteredForDispatch(t *testing.T) {
	// Registration is global; make sure our registrar fills the table for the
	// routes the design appendix lists.
	registerUpstreamRoutes()

	wanted := map[string]bool{
		"GET /api/upstreams":                    false,
		"GET /api/upstreams/:name":              false,
		"POST /api/upstreams":                   false,
		"POST /api/upstreams/:name":             false,
		"DELETE /api/upstreams/:name":           false,
		"POST /api/upstream/preview":            false,
		"POST /api/upstream/server_state":       false,
		"POST /api/upstream/convert":            false,
		"GET /api/upstream/availability":        false,
		"GET /api/upstream/availability_ws":     false,
		"GET /api/upstream/sockets":             false,
		"GET /api/upstream/health_check/status": false,
		"PUT /api/upstream/socket/:socket":      false,
	}
	for _, registration := range agentnode.Registrations() {
		key := registration.Method + " " + registration.Route
		if _, ok := wanted[key]; ok {
			wanted[key] = true
		}
	}
	for key, found := range wanted {
		assert.True(t, found, key+" is not registered")
	}
}
