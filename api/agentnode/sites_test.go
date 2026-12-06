package agentnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	nginxiapi "github.com/0xJacky/Nginx-UI/api/nginx"
	sitesapi "github.com/0xJacky/Nginx-UI/api/sites"
	templateapi "github.com/0xJacky/Nginx-UI/api/template"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// siteAPIFakeSite is one site file the fake agent serves to the API tests.
type siteAPIFakeSite struct {
	Name    string
	Content string
	Status  string
}

// siteAPIFakeAgent serves the site facts, the file transaction and the config
// read of a standalone agent. It applies writes to its fake tree so a read
// after a save sees the node's new state.
type siteAPIFakeAgent struct {
	mu          sync.Mutex
	sites       []siteAPIFakeSite
	configs     map[string]string
	applies     []agentnode.ApplyRequest
	applyStatus int
	applyBody   string
}

func (f *siteAPIFakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/agent/sites":
		f.serveSites(w, r)
	case "/api/agent/files/apply":
		f.serveApply(w, r)
	case "/api/config":
		f.serveConfig(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *siteAPIFakeAgent) serveSites(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	withContent := r.URL.Query().Get("with_content") == "1"

	f.mu.Lock()
	defer f.mu.Unlock()
	data := make([]map[string]any, 0, len(f.sites))
	for _, entry := range f.sites {
		if name != "" && entry.Name != name {
			continue
		}
		record := map[string]any{
			"name":            entry.Name,
			"available_path":  "/srv/nginx/sites-available/" + entry.Name,
			"modified_at":     time.Date(2026, time.December, 5, 10, 0, 0, 0, time.UTC),
			"size":            len(entry.Content),
			"status":          entry.Status,
			"enabled_kind":    "",
			"content_omitted": false,
		}
		if withContent {
			record["content"] = entry.Content
			record["content_sha256"] = siteAPISHA256(entry.Content)
		}
		data = append(data, record)
	}
	writeSiteAPIJSON(w, map[string]any{"conf_dir": "/srv/nginx", "data": data})
}

func (f *siteAPIFakeAgent) serveApply(w http.ResponseWriter, r *http.Request) {
	var request agentnode.ApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.applies = append(f.applies, request)
	status, body := f.applyStatus, f.applyBody
	f.mu.Unlock()

	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	f.applyOperations(request)
	writeSiteAPIJSON(w, agentnode.ApplyResult{Changed: true})
}

func (f *siteAPIFakeAgent) applyOperations(request agentnode.ApplyRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()

	indexOf := func(name string) int {
		for index := range f.sites {
			if f.sites[index].Name == name {
				return index
			}
		}
		return -1
	}
	for _, op := range request.Ops {
		switch op.Op {
		case "write":
			name := strings.TrimPrefix(op.Path, "sites-available/")
			if index := indexOf(name); index >= 0 {
				f.sites[index].Content = op.Content
			} else {
				f.sites = append(f.sites, siteAPIFakeSite{Name: name, Content: op.Content, Status: "disabled"})
			}
		case "remove":
			name := strings.TrimPrefix(op.Path, "sites-available/")
			if index := indexOf(name); index >= 0 {
				f.sites = append(f.sites[:index], f.sites[index+1:]...)
			}
		case "rename":
			oldName := strings.TrimPrefix(op.From, "sites-available/")
			newName := strings.TrimPrefix(op.To, "sites-available/")
			if index := indexOf(oldName); index >= 0 {
				f.sites[index].Name = newName
			}
		case "symlink":
			name := strings.TrimPrefix(op.Path, "sites-enabled/")
			if index := indexOf(name); index >= 0 {
				f.sites[index].Status = "enabled"
			}
		case "remove_link":
			name := strings.TrimPrefix(op.Path, "sites-enabled/")
			name = strings.TrimSuffix(name, "_nginx_ui_maintenance")
			if index := indexOf(name); index >= 0 {
				f.sites[index].Status = "disabled"
			}
		}
	}
}

func (f *siteAPIFakeAgent) serveConfig(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Query().Get("path"), "/")
	f.mu.Lock()
	content, ok := f.configs[path]
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeSiteAPIJSON(w, map[string]any{"content": content, "filepath": "/srv/nginx/" + path})
}

func (f *siteAPIFakeAgent) applyRequests() []agentnode.ApplyRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agentnode.ApplyRequest(nil), f.applies...)
}

func writeSiteAPIJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func siteAPISHA256(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

// setupSiteAPITest returns a node classified as a standalone agent, backed by
// the fake agent. The classification is put in the cache so the handlers do
// not fetch /api/agent/info; the node proxy does the same before dispatch.
func setupSiteAPITest(t *testing.T, agent *siteAPIFakeAgent) *model.Node {
	t.Helper()
	gin.SetMode(gin.TestMode)

	originalCrypto := settings.CryptoSettings.Secret
	originalNodeSecret := settings.NodeSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	originalWhitelist := settings.NginxSettings.LogDirWhiteList
	settings.CryptoSettings.Secret = "agentnode-site-api-root"
	settings.NodeSettings.Secret = "agentnode-site-api-node"
	settings.NodeSettings.InstanceID = "55555555-5555-4555-8555-555555555555"
	settings.NginxSettings.LogDirWhiteList = []string{"/var/log/nginx", "/srv/nginx"}
	agentnode.ResetInfoCache()
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.Secret = originalNodeSecret
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.NginxSettings.LogDirWhiteList = originalWhitelist
		agentnode.ResetInfoCache()
		model.Use(nil)
	})

	database, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}, &model.AgentSiteMeta{}))
	model.Use(database)
	query.SetDefault(database)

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
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("agentnode-site-api-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)

	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"config", "sites", "files", "logs"},
		ConfDir:       "/srv/nginx",
		LogDefaults: agentnode.LogDefaults{
			Access: "/var/log/nginx/access.log",
			Error:  "/var/log/nginx/error.log",
			Prefix: "/srv/nginx",
		},
	})
	return node
}

// siteAPIEngine mounts the original routes behind a middleware that mimics the
// node proxy: it puts the node in the context and stops the chain when the
// controller handles the request itself.
func siteAPIEngine(t *testing.T, node *model.Node) *gin.Engine {
	t.Helper()
	registerSiteRoutes()

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set(agentnode.NodeContextKey, node)
		if agentnode.Dispatch(c) {
			c.Abort()
			return
		}
		c.Next()
	})
	api := engine.Group("/api")
	sitesapi.InitRouter(api)
	templateapi.InitRouter(api)
	nginxiapi.InitRouter(api)
	return engine
}

func doSiteAPI(t *testing.T, engine *gin.Engine, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func newSiteAPIAgent(t *testing.T) *siteAPIFakeAgent {
	t.Helper()
	return &siteAPIFakeAgent{
		configs: make(map[string]string),
		sites: []siteAPIFakeSite{
			{
				Name:    "app",
				Content: "server {\n    listen 443 ssl;\n    server_name app.example.com;\n    access_log /var/log/nginx/app.access.log;\n    location / {\n        proxy_pass http://127.0.0.1:8080;\n    }\n}\n",
				Status:  "enabled",
			},
			{
				Name:    "idle",
				Content: "server {\n    listen 80;\n    server_name idle.example.com;\n}\n",
				Status:  "disabled",
			},
		},
	}
}

func TestSiteListAPIResponseShape(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	// A description stored by a previous save must come back in the list.
	require.NoError(t, agentnode.SaveSiteMeta(context.Background(), node.ID, "app", agentnode.SiteMeta{Description: "application"}))

	record := doSiteAPI(t, siteAPIEngine(t, node), http.MethodGet, "/api/sites", "")
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())

	var body struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(record.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)

	byName := map[string]map[string]any{}
	for _, item := range body.Data {
		byName[item["name"].(string)] = item
	}
	app := byName["app"]
	assert.Equal(t, "application", app["description"])
	assert.Equal(t, "enabled", app["status"])
	assert.Equal(t, float64(0), app["namespace_id"])
	assert.NotContains(t, app, "namespace")
	require.NotEmpty(t, app["urls"])
	assert.Equal(t, []any{"https://app.example.com"}, app["urls"])
	assert.Equal(t, "/var/log/nginx/app.access.log", app["access_log_path"])
	assert.Equal(t, "", app["content"], "the list never carries the site content")

	idle := byName["idle"]
	assert.Equal(t, "disabled", idle["status"])
	assert.Equal(t, float64(2), idle["index"])
}

func TestSiteListAPIUnreachableAgent(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)
	// Point the node at a port nothing listens on.
	node.URL = "http://127.0.0.1:1"
	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"sites", "files", "logs"},
	})

	record := doSiteAPI(t, engine, http.MethodGet, "/api/sites", "")
	require.Equal(t, http.StatusBadGateway, record.Code, record.Body.String())
	assert.Contains(t, record.Body.String(), "is unreachable")
}

func TestSiteGetAPIResponseShape(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)

	record := doSiteAPI(t, engine, http.MethodGet, "/api/sites/app", "")
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(record.Body.Bytes(), &body))
	assert.Equal(t, "app", body["name"])
	assert.Equal(t, "enabled", body["status"])
	assert.Equal(t, "/srv/nginx/sites-available/app", body["filepath"])
	assert.False(t, body["advanced"].(bool))
	assert.NotNil(t, body["tokenized"])
	assert.Contains(t, body["config"], "listen")
	assert.Equal(t, []any{}, body["sync_node_ids"])
	assert.Equal(t, float64(0), body["namespace_id"])
	assert.Contains(t, body, "proxy_targets")

	// Switch to advanced mode: the raw content is returned without a token.
	advance := doSiteAPI(t, engine, http.MethodPost, "/api/sites/app/advance", `{"advanced":true}`)
	require.Equal(t, http.StatusOK, advance.Code, advance.Body.String())
	record = doSiteAPI(t, engine, http.MethodGet, "/api/sites/app", "")
	require.Equal(t, http.StatusOK, record.Code)
	body = map[string]any{}
	require.NoError(t, json.Unmarshal(record.Body.Bytes(), &body))
	assert.True(t, body["advanced"].(bool))
	assert.NotContains(t, body, "tokenized")

	record = doSiteAPI(t, engine, http.MethodGet, "/api/sites/missing", "")
	require.Equal(t, http.StatusNotFound, record.Code)
	assert.Contains(t, record.Body.String(), "file not found")
}

func TestSiteSaveAPIReturnsUpdatedSite(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)
	previousSHA256 := siteAPISHA256(agent.sites[0].Content)

	const content = "server {\n    listen 8080;\n    server_name saved.example.com;\n}\n"
	record := doSiteAPI(t, engine, http.MethodPost, "/api/sites/app",
		`{"content":`+siteAPIJSONString(content)+`,"overwrite":true,"description":"saved","post_action":"reload_nginx"}`)
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(record.Body.Bytes(), &body))
	assert.Equal(t, "app", body["name"])
	assert.Contains(t, body["config"], "listen 8080")
	assert.Equal(t, "saved", body["description"])

	requests := agent.applyRequests()
	require.Len(t, requests, 1)
	assert.Equal(t, "reload", requests[0].Apply)
	require.Len(t, requests[0].Ops, 1)
	assert.Equal(t, "write", requests[0].Ops[0].Op)
	assert.Equal(t, "sites-available/app", requests[0].Ops[0].Path)
	assert.Equal(t, previousSHA256, requests[0].Ops[0].IfMatch)
	assert.False(t, requests[0].AllowRestrictedDirectives)

	meta, err := agentnode.SiteMetaFor(context.Background(), node.ID, "app")
	require.NoError(t, err)
	assert.Equal(t, "saved", meta.Description)
}

func TestSiteSaveAPIRejectsRestrictedDirective(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)

	record := doSiteAPI(t, engine, http.MethodPost, "/api/sites/app",
		`{"content":"load_module modules/ngx_http_js_module.so;\nserver {}\n","overwrite":true,"allow_restricted_directives":true}`)
	require.NotEqual(t, http.StatusOK, record.Code, record.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(record.Body.Bytes(), &body))
	assert.Equal(t, "config", body["scope"])
	assert.Equal(t, float64(40017), body["code"])
	assert.Zero(t, len(agent.applyRequests()), "the node must not be touched")
}

func TestSiteSaveAPIMapsAgentStatuses(t *testing.T) {
	for _, tc := range []struct {
		status  int
		message string
	}{
		{http.StatusConflict, "file changed since it was read"},
		{http.StatusUnprocessableEntity, "nginx error: unexpected end of file"},
		{http.StatusServiceUnavailable, "another apply is running"},
	} {
		agent := newSiteAPIAgent(t)
		node := setupSiteAPITest(t, agent)
		engine := siteAPIEngine(t, node)
		agent.applyStatus = tc.status
		agent.applyBody = `{"scope":"nginx","code":50000,"message":"` + tc.message + `"}`

		record := doSiteAPI(t, engine, http.MethodPost, "/api/sites/app",
			`{"content":"server {\n    listen 80;\n}\n","overwrite":true}`)
		require.Equal(t, tc.status, record.Code, record.Body.String())
		assert.Contains(t, record.Body.String(), tc.message)
	}
}

func TestSiteEnableDisableDeleteAPIShape(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)

	record := doSiteAPI(t, engine, http.MethodPost, "/api/sites/idle/enable", "")
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())
	assert.JSONEq(t, `{"message":"ok"}`, record.Body.String())

	record = doSiteAPI(t, engine, http.MethodPost, "/api/sites/app/disable", "")
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())
	assert.JSONEq(t, `{"message":"ok"}`, record.Body.String())

	record = doSiteAPI(t, engine, http.MethodDelete, "/api/sites/app", "")
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())
	assert.JSONEq(t, `{"message":"ok"}`, record.Body.String())

	// Deleting an enabled site is refused with the local semantics.
	record = doSiteAPI(t, engine, http.MethodDelete, "/api/sites/idle", "")
	require.Equal(t, http.StatusConflict, record.Code)
	assert.Contains(t, record.Body.String(), "site is enabled")
}

func TestSiteBatchEnableAPIIsOneTransaction(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)

	record := doSiteAPI(t, engine, http.MethodPost, "/api/sites/batch/enable", `{"names":["idle"]}`)
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())
	requests := agent.applyRequests()
	require.Len(t, requests, 1)
	assert.Equal(t, "reload", requests[0].Apply)
	require.Len(t, requests[0].Ops, 1)
	assert.Equal(t, "symlink", requests[0].Ops[0].Op)

	record = doSiteAPI(t, engine, http.MethodPost, "/api/sites/batch/enable", `{"names":["idle","missing"]}`)
	require.Equal(t, http.StatusNotFound, record.Code, record.Body.String())
	assert.Len(t, agent.applyRequests(), 1, "a failed batch must not start a transaction")

	record = doSiteAPI(t, engine, http.MethodPost, "/api/sites/batch/enable", `{"names":["../escape"]}`)
	require.Equal(t, http.StatusBadRequest, record.Code, record.Body.String())
	assert.Contains(t, record.Body.String(), "invalid site name")
}

func TestSiteLogsAPIResponseShape(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)

	record := doSiteAPI(t, engine, http.MethodGet, "/api/sites/app/logs", "")
	require.Equal(t, http.StatusOK, record.Code, record.Body.String())

	var body struct {
		Logs []map[string]any `json:"logs"`
	}
	require.NoError(t, json.Unmarshal(record.Body.Bytes(), &body))
	require.Len(t, body.Logs, 2)
	assert.Equal(t, "access", body.Logs[0]["type"])
	assert.Equal(t, "/var/log/nginx/app.access.log", body.Logs[0]["path"])
	assert.Equal(t, false, body.Logs[0]["inherited"])
	// An error_log is not declared: the agent default is inherited.
	assert.Equal(t, "error", body.Logs[1]["type"])
	assert.Equal(t, "/var/log/nginx/error.log", body.Logs[1]["path"])
	assert.Equal(t, true, body.Logs[1]["inherited"])
}

func TestSiteLogsAPIRequiresLogsCapability(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)
	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"config", "sites", "files"},
	})

	record := doSiteAPI(t, engine, http.MethodGet, "/api/sites/app/logs", "")
	require.Equal(t, http.StatusNotImplemented, record.Code, record.Body.String())
	assert.Contains(t, record.Body.String(), "logs")
}

func TestDefaultTemplateAndNgxRoutesAreDispatched(t *testing.T) {
	agent := newSiteAPIAgent(t)
	node := setupSiteAPITest(t, agent)
	engine := siteAPIEngine(t, node)

	// The reference engine mounts the original handlers without dispatch; the
	// dispatched answers must be byte-for-byte what the local controller
	// produces, because content generation stays on the controller.
	reference := gin.New()
	referenceAPI := reference.Group("/api")
	templateapi.InitRouter(referenceAPI)
	nginxiapi.InitRouter(referenceAPI)

	for _, testCase := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/default_site_template", ""},
		{http.MethodPost, "/api/templates/quick_config", `{"type":"static","domains":["static.example.com"],"web_root":"/var/www/html"}`},
		{http.MethodPost, "/api/ngx/format_code", `{"content":"server { listen 80; }"}`},
		{http.MethodPost, "/api/ngx/tokenize_config", `{"content":"server {\n    listen 80;\n}\n"}`},
		{http.MethodPost, "/api/ngx/build_config", `{"servers":[{"directives":[{"directive":"listen","params":"80"}]}]}`},
	} {
		dispatched := doSiteAPI(t, engine, testCase.method, testCase.path, testCase.body)
		local := doSiteAPI(t, reference, testCase.method, testCase.path, testCase.body)
		require.Equal(t, http.StatusOK, dispatched.Code, testCase.path+": "+dispatched.Body.String())
		require.Equal(t, local.Code, dispatched.Code, testCase.path)
		assert.JSONEq(t, local.Body.String(), dispatched.Body.String(), testCase.path)
	}
}

func TestSiteRoutesAreRegisteredForDispatch(t *testing.T) {
	registerSiteRoutes()

	expected := map[string]string{
		"GET /api/sites":                           "sites",
		"GET /api/sites/:name":                     "sites",
		"POST /api/sites/:name":                    "sites",
		"DELETE /api/sites/:name":                  "sites",
		"POST /api/sites/:name/enable":             "sites",
		"POST /api/sites/:name/disable":            "sites",
		"POST /api/sites/:name/rename":             "sites",
		"POST /api/sites/:name/duplicate":          "sites",
		"POST /api/sites/:name/advance":            "sites",
		"POST /api/sites/batch/enable":             "sites",
		"POST /api/sites/batch/disable":            "sites",
		"GET /api/sites/:name/logs":                "logs",
		"GET /api/default_site_template":           "sites",
		"GET /api/templates/configs":               "sites",
		"GET /api/templates/blocks":                "sites",
		"GET /api/templates/block/:name":           "sites",
		"POST /api/templates/block/:name":          "sites",
		"POST /api/templates/quick_config":         "sites",
		"POST /api/templates/quick_config/analyze": "sites",
		"POST /api/ngx/build_config":               "sites",
		"POST /api/ngx/tokenize_config":            "sites",
		"POST /api/ngx/format_code":                "sites",
	}

	registered := make(map[string]string)
	for _, registration := range agentnode.Registrations() {
		registered[registration.Method+" "+registration.Route] = registration.Capability
	}
	for route, capability := range expected {
		require.Contains(t, registered, route)
		assert.Equal(t, capability, registered[route], route)
	}
}

// jsonString encodes s as a JSON string so a test body can embed a site file.
func siteAPIJSONString(s string) string {
	encoded, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
