package agentnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// siteTestAgentSite is one site file the fake agent serves.
type siteTestAgentSite struct {
	Name     string
	Content  string
	Status   string
	Kind     string
	Target   string
	Size     int64
	Modified time.Time
	Error    string
	// OmitContent makes the list report the file without its content, the way
	// the node answers for a file above its per-file limit.
	OmitContent bool
	// EnabledPath is the enabled link the fake agent reports, matching the
	// path it was created under (a .conf path on a Windows node).
	EnabledPath string
}

// siteTestAgent is a minimal standalone agent for the controller tests. It serves
// the site facts, the file transaction and the config read the controller uses;
// it does not verify the node signature, because the tests exercise the
// controller side of the protocol.
type siteTestAgent struct {
	mu            sync.Mutex
	t             *testing.T
	server        *httptest.Server
	sites         []siteTestAgentSite
	configs       map[string]string
	applyRequests []ApplyRequest
	applyStatus   int
	applyBody     string
	abortApply    bool
	siteRequests  []url.Values
	// nodeOS is reported by GET /api/node. An empty value answers without an
	// operating system, like a legacy agent.
	nodeOS string
	// nodeFactsStatus makes GET /api/node fail with that HTTP status.
	nodeFactsStatus int
	nodeFactsCalls  int
}

func newSiteTestAgent(t *testing.T) *siteTestAgent {
	t.Helper()
	agent := &siteTestAgent{
		t:           t,
		configs:     make(map[string]string),
		applyStatus: http.StatusOK,
		nodeOS:      "linux",
	}
	agent.server = httptest.NewServer(http.HandlerFunc(agent.serveHTTP))
	t.Cleanup(agent.server.Close)
	return agent
}

func (a *siteTestAgent) addSite(site siteTestAgentSite) {
	if site.Status == "" {
		site.Status = "disabled"
	}
	if site.Modified.IsZero() {
		site.Modified = time.Date(2026, time.December, 5, 10, 0, 0, 0, time.UTC)
	}
	if site.Size == 0 {
		site.Size = int64(len(site.Content))
	}
	a.mu.Lock()
	a.sites = append(a.sites, site)
	a.mu.Unlock()
}

func (a *siteTestAgent) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/agent/sites":
		a.handleSites(w, r)
	case "/api/agent/files/apply":
		a.handleApply(w, r)
	case "/api/config":
		a.handleConfig(w, r)
	case "/api/node":
		a.handleNodeFacts(w, r)
	default:
		writeSiteTestJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	}
}

func (a *siteTestAgent) handleNodeFacts(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.nodeFactsCalls++
	status := a.nodeFactsStatus
	goos := a.nodeOS
	a.mu.Unlock()
	if status != 0 {
		writeSiteTestJSON(w, status, map[string]any{"message": "node facts unavailable"})
		return
	}
	runtimeInfo := map[string]any{}
	if goos != "" {
		runtimeInfo["os"] = goos
	}
	writeSiteTestJSON(w, http.StatusOK, map[string]any{
		"node_runtime_info": runtimeInfo,
		"agent_mode":        true,
		"agent_protocol":    2,
	})
}

func (a *siteTestAgent) handleSites(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	sites := append([]siteTestAgentSite(nil), a.sites...)
	a.mu.Unlock()
	name := r.URL.Query().Get("name")
	withContent := r.URL.Query().Get("with_content") == "1"
	a.mu.Lock()
	a.siteRequests = append(a.siteRequests, r.URL.Query())
	a.mu.Unlock()

	data := make([]map[string]any, 0, len(sites))
	for _, entry := range sites {
		if name != "" && entry.Name != name {
			continue
		}
		record := map[string]any{
			"name":            entry.Name,
			"available_path":  "/etc/nginx/sites-available/" + entry.Name,
			"modified_at":     entry.Modified,
			"size":            entry.Size,
			"status":          entry.Status,
			"enabled_kind":    entry.Kind,
			"enabled_target":  entry.Target,
			"enabled_path":    entry.EnabledPath,
			"content_omitted": withContent && entry.Error == "" && entry.OmitContent,
			"error":           entry.Error,
		}
		if withContent && entry.Error == "" && !entry.OmitContent {
			record["content"] = entry.Content
			record["content_sha256"] = siteTestSHA256(entry.Content)
		}
		data = append(data, record)
	}

	writeSiteTestJSON(w, http.StatusOK, map[string]any{
		"conf_dir": "/etc/nginx",
		"data":     data,
	})
}

func (a *siteTestAgent) handleApply(w http.ResponseWriter, r *http.Request) {
	var request ApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeSiteTestJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid body"})
		return
	}
	a.mu.Lock()
	a.applyRequests = append(a.applyRequests, request)
	status := a.applyStatus
	body := a.applyBody
	abort := a.abortApply
	a.mu.Unlock()

	if abort {
		// Drop the connection without an answer, the way a node that dies in
		// the middle of an apply looks to the controller.
		panic(http.ErrAbortHandler)
	}
	if status != http.StatusOK {
		writeSiteTestJSON(w, status, map[string]any{"message": body})
		return
	}
	if !a.applyFileOperations(w, request) {
		return
	}
	response := map[string]any{"changed": true, "ops": []any{}}
	if request.Apply != "none" {
		response["test"] = map[string]any{"message": "test is successful", "level": 1}
	}
	if request.Apply == "reload" {
		response["reload"] = map[string]any{"message": "reloaded", "level": 1}
	}
	writeSiteTestJSON(w, http.StatusOK, response)
}

// applyFileOperations mutates the fake site tree so a read after a write sees
// the result, like the real node. It answers and reports false on a conflict.
func (a *siteTestAgent) applyFileOperations(w http.ResponseWriter, request ApplyRequest) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	indexOf := func(name string) int {
		for index := range a.sites {
			if a.sites[index].Name == name {
				return index
			}
		}
		return -1
	}
	conflict := func(message string) bool {
		writeSiteTestJSON(w, http.StatusConflict, map[string]any{"message": message})
		return false
	}

	for _, op := range request.Ops {
		switch op.Op {
		case "write":
			name := strings.TrimPrefix(op.Path, "sites-available/")
			index := indexOf(name)
			switch {
			case op.IfMatch == "absent" && index >= 0:
				return conflict("the file already exists")
			case op.IfMatch != "" && op.IfMatch != "absent" && index < 0:
				return conflict("file does not exist")
			case op.IfMatch != "" && op.IfMatch != "absent" &&
				siteTestSHA256(a.sites[index].Content) != op.IfMatch:
				return conflict("file changed since it was read")
			}
			if index >= 0 {
				a.sites[index].Content = op.Content
				a.sites[index].Size = int64(len(op.Content))
			} else {
				a.sites = append(a.sites, siteTestAgentSite{
					Name:     name,
					Content:  op.Content,
					Status:   "disabled",
					Size:     int64(len(op.Content)),
					Modified: time.Now(),
				})
			}
		case "remove":
			name := strings.TrimPrefix(op.Path, "sites-available/")
			if index := indexOf(name); index >= 0 {
				a.sites = append(a.sites[:index], a.sites[index+1:]...)
			}
		case "rename":
			oldName := strings.TrimPrefix(op.From, "sites-available/")
			newName := strings.TrimPrefix(op.To, "sites-available/")
			if index := indexOf(oldName); index >= 0 {
				a.sites[index].Name = newName
			}
		case "symlink":
			name := siteTestEnabledLinkName(op.Path)
			if index := indexOf(name); index >= 0 {
				a.sites[index].Status = "enabled"
				a.sites[index].Kind = "symlink"
				a.sites[index].Target = op.Target
				a.sites[index].EnabledPath = "/etc/nginx/" + op.Path
			}
		case "remove_link":
			name := siteTestEnabledLinkName(op.Path)
			if index := indexOf(name); index >= 0 {
				a.sites[index].Status = "disabled"
				a.sites[index].Kind = ""
				a.sites[index].EnabledPath = ""
			}
		}
	}
	return true
}

// siteTestEnabledLinkName maps a sites-enabled path back to its site name the
// way a Windows agent does: the maintenance marker and the .conf suffix are not
// part of the site name.
func siteTestEnabledLinkName(path string) string {
	name := strings.TrimPrefix(path, "sites-enabled/")
	name = strings.TrimSuffix(name, ".conf")
	return strings.TrimSuffix(name, "_nginx_ui_maintenance")
}

func (a *siteTestAgent) handleConfig(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	a.mu.Lock()
	content, ok := a.configs[path]
	a.mu.Unlock()
	if !ok {
		writeSiteTestJSON(w, http.StatusInternalServerError, map[string]any{"message": "file not found"})
		return
	}
	writeSiteTestJSON(w, http.StatusOK, map[string]any{
		"path":    path,
		"content": content,
	})
}

func (a *siteTestAgent) applyRequestsCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.applyRequests)
}

func (a *siteTestAgent) lastApplyRequest(t *testing.T) ApplyRequest {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NotEmpty(t, a.applyRequests)
	return a.applyRequests[len(a.applyRequests)-1]
}

func (a *siteTestAgent) setApplyError(status int, message string) {
	a.mu.Lock()
	a.applyStatus = status
	a.applyBody = message
	a.mu.Unlock()
}

func (a *siteTestAgent) setNodeOS(goos string) {
	a.mu.Lock()
	a.nodeOS = goos
	a.mu.Unlock()
}

func (a *siteTestAgent) setNodeFactsStatus(status int) {
	a.mu.Lock()
	a.nodeFactsStatus = status
	a.mu.Unlock()
}

func (a *siteTestAgent) nodeFactsRequestCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.nodeFactsCalls
}

func writeSiteTestJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func siteTestSHA256(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

func siteTestContext() context.Context {
	return context.Background()
}

func siteTestInfo() *Info {
	return &Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"sites", "files", "config"},
		ConfDir:       "/etc/nginx",
		LogDefaults: LogDefaults{
			Access: "/var/log/nginx/access.log",
			Error:  "/var/log/nginx/error.log",
			Prefix: "/etc/nginx",
		},
	}
}

func newSiteTestNode(t *testing.T, agent *siteTestAgent) *model.Node {
	t.Helper()
	withTestSettings(t)
	database := newTestDB(t)
	return newTestAgentNode(t, database, "agent", agent.server.URL)
}

func TestListSitesFromAgent(t *testing.T) {
	withSiteTestLogWhitelist(t, "/var/log/nginx", "/etc/nginx")
	agent := newSiteTestAgent(t)
	content := `server {
    listen 443 ssl;
    server_name example.com;
    access_log /var/log/nginx/example.access.log;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}
`
	agent.addSite(siteTestAgentSite{Name: "example", Content: content, Status: "enabled", Kind: "symlink"})
	agent.addSite(siteTestAgentSite{
		Name:     "plain",
		Content:  "server {\n    listen 80;\n    server_name plain.example.com;\n}\n",
		Status:   "disabled",
		Modified: time.Date(2026, time.December, 4, 9, 0, 0, 0, time.UTC),
	})
	node := newSiteTestNode(t, agent)
	require.NoError(t, SaveSiteMeta(siteTestContext(), node.ID, "example", SiteMeta{Description: "the example"}))

	records, err := ListSites(siteTestContext(), node, siteTestInfo(), SiteListOptions{})
	require.NoError(t, err)
	require.Len(t, records, 2)

	byName := map[string]config.Config{}
	for _, record := range records {
		byName[record.Name] = record
	}

	example := byName["example"]
	assert.Equal(t, "enabled", string(example.Status))
	assert.Equal(t, "the example", example.Description)
	assert.Equal(t, []string{"https://example.com"}, example.Urls)
	require.Len(t, example.ProxyTargets, 1)
	assert.Equal(t, "127.0.0.1", example.ProxyTargets[0].Host)
	assert.Equal(t, "8080", example.ProxyTargets[0].Port)
	assert.Equal(t, "/var/log/nginx/example.access.log", example.AccessLogPath)
	assert.False(t, example.AccessLogInherited)
	// No error_log directive: the agent default is inherited.
	assert.Equal(t, "/var/log/nginx/error.log", example.ErrorLogPath)
	assert.True(t, example.ErrorLogInherited)
	assert.NotZero(t, example.Index)
	assert.False(t, example.IsDir)
	assert.Equal(t, int64(len(content)), example.Size)

	plain := byName["plain"]
	assert.Equal(t, "disabled", string(plain.Status))
	assert.Empty(t, plain.Description)
}

func TestListSitesFiltersAndSort(t *testing.T) {
	agent := newSiteTestAgent(t)
	agent.addSite(siteTestAgentSite{Name: "alpha", Content: "server {\n    listen 80;\n    server_name alpha.example.com;\n}\n", Status: "enabled"})
	agent.addSite(siteTestAgentSite{Name: "beta", Content: "server {\n    listen 80;\n    server_name beta.example.com;\n}\n", Status: "disabled"})
	node := newSiteTestNode(t, agent)

	records, err := ListSites(siteTestContext(), node, siteTestInfo(), SiteListOptions{Search: "beta"})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "beta", records[0].Name)

	records, err = ListSites(siteTestContext(), node, siteTestInfo(), SiteListOptions{Status: "enabled"})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "alpha", records[0].Name)

	records, err = ListSites(siteTestContext(), node, siteTestInfo(), SiteListOptions{OrderBy: "name", Sort: "asc"})
	require.NoError(t, err)
	require.Len(t, records, 2)
	assert.Equal(t, "alpha", records[0].Name)
	assert.Equal(t, uint64(1), records[0].Index)
	assert.Equal(t, uint64(2), records[1].Index)
}

func TestListSitesExpandsManagedUpstream(t *testing.T) {
	agent := newSiteTestAgent(t)
	content := "server {\n    listen 80;\n    server_name upstream.example.com;\n    location / {\n        proxy_pass http://backend_pool;\n    }\n}\n"
	agent.addSite(siteTestAgentSite{Name: "upstream", Content: content, Status: "enabled"})
	agent.configs["conf.d/upstream-backend_pool.conf"] = "upstream backend_pool {\n    server 10.0.0.7:9000;\n}\n"
	node := newSiteTestNode(t, agent)

	records, err := ListSites(siteTestContext(), node, siteTestInfo(), SiteListOptions{})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Len(t, records[0].ProxyTargets, 1)
	assert.Equal(t, "10.0.0.7", records[0].ProxyTargets[0].Host)
	assert.Equal(t, "9000", records[0].ProxyTargets[0].Port)
	assert.Equal(t, "upstream", records[0].ProxyTargets[0].Type)
}

func TestListSitesUnreachable(t *testing.T) {
	agent := newSiteTestAgent(t)
	node := newSiteTestNode(t, agent)
	agent.server.Close()

	_, err := ListSites(siteTestContext(), node, siteTestInfo(), SiteListOptions{})
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, http.StatusBadGateway, agentErr.Status)
	assert.Contains(t, agentErr.Message, "is unreachable")
}

func TestGetSiteBasicAndAdvanced(t *testing.T) {
	agent := newSiteTestAgent(t)
	content := "server {\n\tlisten 80;\n\tserver_name basic.example.com;\n}\n"
	agent.addSite(siteTestAgentSite{Name: "basic", Content: content, Status: "enabled"})
	node := newSiteTestNode(t, agent)

	detail, err := GetSite(siteTestContext(), node, "basic")
	require.NoError(t, err)
	assert.Equal(t, "basic", detail.Name)
	assert.Equal(t, "/etc/nginx/sites-available/basic", detail.Filepath)
	require.NotNil(t, detail.Tokenized)
	// The editor saves and re-reads by the tokenized name, so it must be the
	// site name and not the "." a content-only parse produces.
	assert.Equal(t, "basic", detail.Tokenized.Name)
	assert.Equal(t, "/etc/nginx/sites-available/basic", detail.Tokenized.FileName)
	assert.NotEmpty(t, detail.Config)
	assert.Equal(t, site.StatusEnabled, detail.Status)
	require.NotNil(t, detail.Site)
	assert.Equal(t, uint64(0), detail.ID)
	assert.Equal(t, []uint64{}, detail.SyncNodeIDs)

	require.NoError(t, SaveSiteMeta(siteTestContext(), node.ID, "basic", SiteMeta{Advanced: true, Description: "advanced"}))
	detail, err = GetSite(siteTestContext(), node, "basic")
	require.NoError(t, err)
	assert.True(t, detail.Advanced)
	assert.Equal(t, "advanced", detail.Description)
	assert.Equal(t, content, detail.Config)
	assert.Nil(t, detail.Tokenized)

	_, err = GetSite(siteTestContext(), node, "missing")
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, http.StatusNotFound, agentErr.Status)
	assert.Equal(t, "file not found", agentErr.Message)
}

func TestSaveSiteFlow(t *testing.T) {
	t.Run("new site is written without a test", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		node := newSiteTestNode(t, agent)

		_, err := SaveSite(siteTestContext(), node, "new", SiteSaveInput{
			Content:   "server {\n    listen 80;\n}\n",
			Overwrite: true,
		})
		require.NoError(t, err)

		request := agent.lastApplyRequest(t)
		assert.Equal(t, "none", request.Apply)
		require.Len(t, request.Ops, 1)
		op := request.Ops[0]
		assert.Equal(t, "write", op.Op)
		assert.Equal(t, "sites-available/new", op.Path)
		assert.Equal(t, "absent", op.IfMatch)
		require.NotNil(t, op.Mode)
		assert.Equal(t, 0o644, *op.Mode)
		assert.False(t, request.AllowRestrictedDirectives)
	})

	t.Run("enabled site is reloaded on post_action", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		current := "server {\n    listen 80;\n}\n"
		agent.addSite(siteTestAgentSite{Name: "app", Content: current, Status: "enabled", Kind: "symlink"})
		node := newSiteTestNode(t, agent)

		_, err := SaveSite(siteTestContext(), node, "app", SiteSaveInput{
			Content:    "server {\n    listen 8080;\n}\n",
			Overwrite:  true,
			PostAction: model.PostSyncActionReloadNginx,
		})
		require.NoError(t, err)

		request := agent.lastApplyRequest(t)
		assert.Equal(t, "reload", request.Apply)
		assert.Equal(t, siteTestSHA256(current), request.Ops[0].IfMatch)
	})

	t.Run("enabled site without post_action is only tested", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "enabled"})
		node := newSiteTestNode(t, agent)

		_, err := SaveSite(siteTestContext(), node, "app", SiteSaveInput{
			Content:   "server {\n    listen 81;\n}\n",
			Overwrite: true,
		})
		require.NoError(t, err)
		assert.Equal(t, "test", agent.lastApplyRequest(t).Apply)
	})

	t.Run("existing site without overwrite is refused", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		_, err := SaveSite(siteTestContext(), node, "app", SiteSaveInput{Content: "server {}\n"})
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusConflict, agentErr.Status)
		assert.Zero(t, agent.applyRequestsCount())
	})

	t.Run("restricted directive never reaches the agent", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		node := newSiteTestNode(t, agent)

		_, err := SaveSite(siteTestContext(), node, "restricted", SiteSaveInput{
			Content:   "load_module modules/ngx_http_js_module.so;\nserver {}\n",
			Overwrite: true,
		})
		require.Error(t, err)
		var restrictive *config.RestrictedDirectiveError
		require.ErrorAs(t, err, &restrictive)
		assert.Zero(t, agent.applyRequestsCount())
	})

	t.Run("agent conflicts and test failures are relayed", func(t *testing.T) {
		for _, tc := range []struct {
			status  int
			message string
		}{
			{http.StatusConflict, "file changed since it was read"},
			{http.StatusUnprocessableEntity, "nginx error: unexpected end of file"},
			{http.StatusServiceUnavailable, "another apply is running"},
		} {
			agent := newSiteTestAgent(t)
			node := newSiteTestNode(t, agent)
			agent.setApplyError(tc.status, tc.message)

			_, err := SaveSite(siteTestContext(), node, "app", SiteSaveInput{
				Content:   "server {\n    listen 80;\n}\n",
				Overwrite: true,
			})
			var agentErr *Error
			require.ErrorAs(t, err, &agentErr)
			assert.Equal(t, tc.status, agentErr.Status)
			assert.Equal(t, tc.message, agentErr.Message)
		}
	})

	t.Run("unreachable agent fails the read before the write", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		node := newSiteTestNode(t, agent)
		agent.server.Close()

		_, err := SaveSite(siteTestContext(), node, "app", SiteSaveInput{
			Content:   "server {\n    listen 80;\n}\n",
			Overwrite: true,
		})
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusBadGateway, agentErr.Status)
		assert.Contains(t, agentErr.Message, "is unreachable")
	})

	t.Run("a write the agent never answers is an unknown outcome", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		node := newSiteTestNode(t, agent)
		agent.mu.Lock()
		agent.abortApply = true
		agent.mu.Unlock()

		_, err := SaveSite(siteTestContext(), node, "app", SiteSaveInput{
			Content:   "server {\n    listen 80;\n}\n",
			Overwrite: true,
		})
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusGatewayTimeout, agentErr.Status)
		assert.Contains(t, agentErr.Message, "outcome is unknown")
	})
}

func TestEnableSite(t *testing.T) {
	t.Run("disabled site is linked", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, EnableSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "reload", request.Apply)
		require.Len(t, request.Ops, 1)
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/app", Target: "../sites-available/app"}, request.Ops[0])
	})

	t.Run("maintenance marker is cleared", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "maintenance", Kind: "symlink"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, EnableSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 2)
		assert.Equal(t, "remove_link", request.Ops[0].Op)
		assert.Equal(t, "sites-enabled/app_nginx_ui_maintenance", request.Ops[0].Path)
		assert.Equal(t, "symlink", request.Ops[1].Op)
	})

	t.Run("enabled site is a no-op", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "enabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, EnableSite(siteTestContext(), node, "app"))
		assert.Zero(t, agent.applyRequestsCount())
	})

	t.Run("missing site is not found", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		node := newSiteTestNode(t, agent)

		err := EnableSite(siteTestContext(), node, "missing")
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusNotFound, agentErr.Status)
		assert.Zero(t, agent.applyRequestsCount())
	})
}

func TestDisableSite(t *testing.T) {
	t.Run("enabled site link is removed", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "enabled", Kind: "symlink"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, DisableSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "reload", request.Apply)
		require.Len(t, request.Ops, 1)
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/app"}, request.Ops[0])
	})

	t.Run("maintenance marker is removed", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "maintenance"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, DisableSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 1)
		assert.Equal(t, "sites-enabled/app_nginx_ui_maintenance", request.Ops[0].Path)
	})

	t.Run("disabled site is a no-op", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, DisableSite(siteTestContext(), node, "app"))
		assert.Zero(t, agent.applyRequestsCount())
	})
}

func TestDeleteSite(t *testing.T) {
	t.Run("disabled site is removed without a reload", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)
		require.NoError(t, SaveSiteMeta(siteTestContext(), node.ID, "app", SiteMeta{Description: "gone"}))

		require.NoError(t, DeleteSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "none", request.Apply)
		require.Len(t, request.Ops, 1)
		assert.Equal(t, FileOp{Op: "remove", Path: "sites-available/app"}, request.Ops[0])

		meta, err := SiteMetaFor(siteTestContext(), node.ID, "app")
		require.NoError(t, err)
		assert.Empty(t, meta.Description)
	})

	t.Run("enabled site is refused", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "enabled"})
		node := newSiteTestNode(t, agent)

		err := DeleteSite(siteTestContext(), node, "app")
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusConflict, agentErr.Status)
		assert.Zero(t, agent.applyRequestsCount())
	})

	t.Run("maintenance site is refused", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "maintenance"})
		node := newSiteTestNode(t, agent)

		err := DeleteSite(siteTestContext(), node, "app")
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusConflict, agentErr.Status)
	})
}

func TestRenameSite(t *testing.T) {
	t.Run("enabled site is renamed and relinked in one transaction", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		content := "server {\n    listen 80;\n}\n"
		agent.addSite(siteTestAgentSite{Name: "old", Content: content, Status: "enabled", Kind: "symlink"})
		node := newSiteTestNode(t, agent)
		require.NoError(t, SaveSiteMeta(siteTestContext(), node.ID, "old", SiteMeta{Description: "keep me", Advanced: true}))

		require.NoError(t, RenameSite(siteTestContext(), node, "old", "new"))
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "reload", request.Apply)
		require.Len(t, request.Ops, 3)
		assert.Equal(t, FileOp{Op: "rename", From: "sites-available/old", To: "sites-available/new", IfMatch: siteTestSHA256(content)}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/old"}, request.Ops[1])
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/new", Target: "../sites-available/new"}, request.Ops[2])

		meta, err := SiteMetaFor(siteTestContext(), node.ID, "new")
		require.NoError(t, err)
		assert.Equal(t, "keep me", meta.Description)
		assert.True(t, meta.Advanced)
		old, err := SiteMetaFor(siteTestContext(), node.ID, "old")
		require.NoError(t, err)
		assert.Empty(t, old.Description)
	})

	t.Run("disabled site is renamed without a reload", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "old", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, RenameSite(siteTestContext(), node, "old", "new"))
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "none", request.Apply)
		require.Len(t, request.Ops, 1)
		assert.Equal(t, "rename", request.Ops[0].Op)
	})

	t.Run("destination already exists", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "old", Content: "server {}\n", Status: "disabled"})
		agent.addSite(siteTestAgentSite{Name: "new", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		err := RenameSite(siteTestContext(), node, "old", "new")
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusConflict, agentErr.Status)
		assert.Zero(t, agent.applyRequestsCount())
	})

	t.Run("maintenance site is refused", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "old", Content: "server {}\n", Status: "maintenance"})
		node := newSiteTestNode(t, agent)

		err := RenameSite(siteTestContext(), node, "old", "new")
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusConflict, agentErr.Status)
	})
}

func TestDuplicateSite(t *testing.T) {
	agent := newSiteTestAgent(t)
	content := "server {\n    listen 80;\n    server_name copy.example.com;\n}\n"
	agent.addSite(siteTestAgentSite{Name: "source", Content: content, Status: "enabled"})
	node := newSiteTestNode(t, agent)

	require.NoError(t, DuplicateSite(siteTestContext(), node, "source", "copy"))
	request := agent.lastApplyRequest(t)
	assert.Equal(t, "none", request.Apply)
	require.Len(t, request.Ops, 1)
	op := request.Ops[0]
	assert.Equal(t, "write", op.Op)
	assert.Equal(t, "sites-available/copy", op.Path)
	assert.Equal(t, content, op.Content)
	assert.Equal(t, "absent", op.IfMatch)

	// The write was applied to the fake node, so the destination now exists.
	err := DuplicateSite(siteTestContext(), node, "source", "copy")
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, http.StatusConflict, agentErr.Status)
}

func TestAdvanceSite(t *testing.T) {
	agent := newSiteTestAgent(t)
	node := newSiteTestNode(t, agent)
	require.NoError(t, SaveSiteMeta(siteTestContext(), node.ID, "app", SiteMeta{Description: "keep"}))

	require.NoError(t, AdvanceSite(siteTestContext(), node, "app", true))
	meta, err := SiteMetaFor(siteTestContext(), node.ID, "app")
	require.NoError(t, err)
	assert.True(t, meta.Advanced)
	assert.Equal(t, "keep", meta.Description)
	assert.Zero(t, agent.applyRequestsCount())
	assert.Zero(t, len(agent.siteRequests), "advance must not read the node")
}

func TestSetSitesEnabled(t *testing.T) {
	t.Run("batch enable is one transaction", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "one", Content: "server {}\n", Status: "disabled"})
		agent.addSite(siteTestAgentSite{Name: "two", Content: "server {}\n", Status: "maintenance"})
		agent.addSite(siteTestAgentSite{Name: "three", Content: "server {}\n", Status: "enabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, SetSitesEnabled(siteTestContext(), node, []string{"one", "two", "three", "one"}, true))
		require.Equal(t, 1, agent.applyRequestsCount())
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "reload", request.Apply)
		require.Len(t, request.Ops, 3)
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/one", Target: "../sites-available/one"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/two_nginx_ui_maintenance"}, request.Ops[1])
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/two", Target: "../sites-available/two"}, request.Ops[2])
	})

	t.Run("batch disable is one transaction", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "one", Content: "server {}\n", Status: "enabled"})
		agent.addSite(siteTestAgentSite{Name: "two", Content: "server {}\n", Status: "maintenance"})
		agent.addSite(siteTestAgentSite{Name: "three", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, SetSitesEnabled(siteTestContext(), node, []string{"one", "two", "three"}, false))
		require.Equal(t, 1, agent.applyRequestsCount())
		request := agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 2)
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/one"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/two_nginx_ui_maintenance"}, request.Ops[1])
	})

	t.Run("a missing name fails the whole batch before writing", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "one", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)

		err := SetSitesEnabled(siteTestContext(), node, []string{"one", "missing"}, true)
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusNotFound, agentErr.Status)
		assert.Zero(t, agent.applyRequestsCount())
	})

	t.Run("a node failure leaves nothing applied", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "one", Content: "server {}\n", Status: "disabled"})
		agent.addSite(siteTestAgentSite{Name: "two", Content: "server {}\n", Status: "disabled"})
		node := newSiteTestNode(t, agent)
		agent.setApplyError(http.StatusUnprocessableEntity, "nginx error: bad")

		err := SetSitesEnabled(siteTestContext(), node, []string{"one", "two"}, true)
		var agentErr *Error
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, http.StatusUnprocessableEntity, agentErr.Status)
		require.Equal(t, 1, agent.applyRequestsCount(), "the batch must be one transaction")
	})

	t.Run("all targets already enabled is a no-op", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "one", Content: "server {}\n", Status: "enabled"})
		node := newSiteTestNode(t, agent)

		require.NoError(t, SetSitesEnabled(siteTestContext(), node, []string{"one"}, true))
		assert.Zero(t, agent.applyRequestsCount())
	})
}

func TestSiteLogs(t *testing.T) {
	withSiteTestLogWhitelist(t, "/var/log/nginx", "/etc/nginx")
	agent := newSiteTestAgent(t)
	content := `server {
    access_log logs/relative.access.log;
    error_log /var/log/nginx/app.error.log;
}
`
	agent.addSite(siteTestAgentSite{Name: "app", Content: content, Status: "enabled"})
	node := newSiteTestNode(t, agent)

	logs, err := SiteLogs(siteTestContext(), node, siteTestInfo(), "app")
	require.NoError(t, err)
	require.Len(t, logs, 2)
	assert.Equal(t, site.LogEntry{Type: "access", Path: "/etc/nginx/logs/relative.access.log", Valid: true}, logs[0])
	assert.Equal(t, site.LogEntry{Type: "error", Path: "/var/log/nginx/app.error.log", Valid: true}, logs[1])

	_, err = SiteLogs(siteTestContext(), node, siteTestInfo(), "missing")
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, http.StatusNotFound, agentErr.Status)
}

func TestSiteLogsInheritAgentDefaults(t *testing.T) {
	withSiteTestLogWhitelist(t, "/var/log/nginx", "/etc/nginx")
	agent := newSiteTestAgent(t)
	agent.addSite(siteTestAgentSite{Name: "plain", Content: "server {\n    listen 80;\n}\n", Status: "enabled"})
	node := newSiteTestNode(t, agent)

	logs, err := SiteLogs(siteTestContext(), node, siteTestInfo(), "plain")
	require.NoError(t, err)
	require.Len(t, logs, 2)
	assert.Equal(t, site.LogEntry{Type: "access", Path: "/var/log/nginx/access.log", Inherited: true, Valid: true}, logs[0])
	assert.Equal(t, site.LogEntry{Type: "error", Path: "/var/log/nginx/error.log", Inherited: true, Valid: true}, logs[1])
}

func TestValidateSiteName(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "a..b"} {
		err := ValidateSiteName(name)
		require.NotNil(t, err, name)
		assert.Equal(t, http.StatusBadRequest, err.Status)
		assert.Equal(t, "invalid site name", err.Message)
	}
	for _, name := range []string{"example.com", "a-b_c", "site"} {
		assert.Nil(t, ValidateSiteName(name), name)
	}
}

func TestAgentSiteContentFallsBackToConfigRead(t *testing.T) {
	agent := newSiteTestAgent(t)
	// The list reports the file without content, as it does for a large file.
	agent.addSite(siteTestAgentSite{Name: "big", Content: "server {}\n", Status: "enabled"})
	node := newSiteTestNode(t, agent)
	agent.mu.Lock()
	agent.sites[0].Content = ""
	agent.sites[0].Size = 3 << 20
	agent.sites[0].OmitContent = true
	agent.mu.Unlock()
	agent.configs["sites-available/big"] = "server {\n    listen 80;\n}\n"

	detail, err := GetSite(siteTestContext(), node, "big")
	require.NoError(t, err)
	assert.Contains(t, detail.Config, "listen 80")
}

// withSiteTestLogWhitelist sets the controller-side log directory whitelist
// the log endpoint validates against, and restores it afterwards.
func withSiteTestLogWhitelist(t *testing.T, dirs ...string) {
	t.Helper()
	previous := settings.NginxSettings.LogDirWhiteList
	settings.NginxSettings.LogDirWhiteList = dirs
	t.Cleanup(func() { settings.NginxSettings.LogDirWhiteList = previous })
}

func TestAgentErrorMessagesNeverContainCredential(t *testing.T) {
	agent := newSiteTestAgent(t)
	node := newSiteTestNode(t, agent)
	agent.server.Close()

	_, err := GetSite(siteTestContext(), node, "app")
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.NotContains(t, agentErr.Message, "agent-test-node-secret")
	assert.False(t, errors.Is(err, context.Canceled))
	assert.NotEmpty(t, strings.TrimSpace(agentErr.Message))
}
