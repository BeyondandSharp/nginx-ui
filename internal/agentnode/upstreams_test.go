package agentnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/upstream/convert"
	"github.com/0xJacky/Nginx-UI/internal/upstream/managed"
	"github.com/0xJacky/Nginx-UI/internal/upstream/serverstate"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fake agent below serves the primitives the upstream endpoints read:
// GET /api/agent/sites, GET /api/configs, GET /api/config,
// POST /api/agent/files/apply and POST /api/agent/probe. It records the write
// and probe requests so a test can assert the exact transaction.
type fakeAgent struct {
	mu            sync.Mutex
	confDir       string
	files         map[string]string // path relative to the conf dir -> content
	applyStatus   int
	applyBody     string
	probeStatus   int
	probeBody     string
	probeResults  map[string]ProbeResult
	sitesStatus   int
	configsStatus int
	applies       []ApplyRequest
	probes        [][]string
}

func (f *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/agent/sites":
		f.serveSites(w, r)
	case "/api/configs":
		f.serveConfigs(w, r)
	case "/api/config":
		f.serveConfig(w, r)
	case "/api/agent/files/apply":
		f.serveApply(w, r)
	case "/api/agent/probe":
		f.serveProbe(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeAgent) serveSites(w http.ResponseWriter, r *http.Request) {
	if f.sitesStatus != 0 {
		w.WriteHeader(f.sitesStatus)
		return
	}
	withContent := r.URL.Query().Get("with_content") == "1"

	f.mu.Lock()
	names := make([]string, 0, len(f.files))
	for rel := range f.files {
		if strings.HasPrefix(rel, "sites-available/") {
			names = append(names, rel)
		}
	}
	sort.Strings(names)
	data := make([]map[string]any, 0, len(names))
	for _, rel := range names {
		content := f.files[rel]
		name := strings.TrimPrefix(rel, "sites-available/")
		entry := map[string]any{
			"name":            name,
			"available_path":  f.confDir + "/" + rel,
			"size":            len(content),
			"status":          "enabled",
			"enabled_kind":    "symlink",
			"enabled_target":  "../sites-available/" + name,
			"content_sha256":  contentDigest(content),
			"content_omitted": !withContent,
		}
		if withContent {
			entry["content"] = content
		}
		data = append(data, entry)
	}
	f.mu.Unlock()

	writeJSON(w, map[string]any{"conf_dir": f.confDir, "data": data})
}

func (f *fakeAgent) serveConfigs(w http.ResponseWriter, r *http.Request) {
	if f.configsStatus != 0 {
		w.WriteHeader(f.configsStatus)
		return
	}
	dir := strings.TrimPrefix(r.URL.Query().Get("dir"), "/")

	f.mu.Lock()
	names := make([]string, 0)
	for rel := range f.files {
		if strings.HasPrefix(rel, dir+"/") && strings.Count(rel, "/") == 1 {
			names = append(names, strings.TrimPrefix(rel, dir+"/"))
		}
	}
	sort.Strings(names)
	data := make([]map[string]any, 0, len(names))
	for _, name := range names {
		data = append(data, map[string]any{
			"name":     name,
			"is_dir":   false,
			"filepath": f.confDir + "/" + dir + "/" + name,
		})
	}
	f.mu.Unlock()

	writeJSON(w, map[string]any{"data": data})
}

func (f *fakeAgent) serveConfig(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Query().Get("path"), "/")

	f.mu.Lock()
	content, ok := f.files[rel]
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, map[string]any{
		"name":     rel,
		"content":  content,
		"filepath": f.confDir + "/" + rel,
		"dir":      f.confDir,
	})
}

func (f *fakeAgent) serveApply(w http.ResponseWriter, r *http.Request) {
	var req ApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.applies = append(f.applies, req)
	f.mu.Unlock()

	if f.applyStatus != 0 {
		w.WriteHeader(f.applyStatus)
		_, _ = w.Write([]byte(f.applyBody))
		return
	}

	// Apply the operations to the fake tree so a later read sees the result.
	f.mu.Lock()
	defer f.mu.Unlock()
	updated := make(map[string]string, len(f.files))
	for rel, content := range f.files {
		updated[rel] = content
	}
	for _, op := range req.Ops {
		switch op.Op {
		case "write":
			if op.IfMatch == "absent" {
				if _, exists := updated[op.Path]; exists {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"message":"the file already exists"}`))
					return
				}
			} else if op.IfMatch != "" {
				if contentDigest(updated[op.Path]) != op.IfMatch {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"message":"the file was modified concurrently"}`))
					return
				}
			}
			updated[op.Path] = op.Content
		case "remove":
			delete(updated, op.Path)
		}
	}
	f.files = updated

	writeJSON(w, ApplyResult{Changed: true})
}

func (f *fakeAgent) serveProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sockets []string `json:"sockets"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.probes = append(f.probes, req.Sockets)
	results := make(map[string]ProbeResult, len(req.Sockets))
	for _, socket := range req.Sockets {
		if result, ok := f.probeResults[socket]; ok {
			results[socket] = result
		}
	}
	status, body := f.probeStatus, f.probeBody
	f.mu.Unlock()

	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	writeJSON(w, map[string]any{"results": results})
}

// writeJSON encodes body. The handler runs on an httptest goroutine, so a
// failure is reported through the response body the test asserts on rather
// than through require, which must stay on the test goroutine.
func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// newUpstreamFakeAgent stores files and serves them as a standalone agent node.
func newUpstreamFakeAgent(t *testing.T, files map[string]string) (*fakeAgent, *httptest.Server) {
	t.Helper()
	agent := &fakeAgent{
		confDir:      "/srv/nginx",
		files:        files,
		probeResults: make(map[string]ProbeResult),
	}
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	return agent, server
}

// newUpstreamTestNode sets up the settings, database and node a test needs.
func newUpstreamTestNode(t *testing.T, targetURL string) *model.Node {
	t.Helper()
	withTestSettings(t)
	database := newTestDB(t)
	return newTestAgentNode(t, database, "agent", targetURL)
}

func (f *fakeAgent) applyRequests() []ApplyRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ApplyRequest(nil), f.applies...)
}

func (f *fakeAgent) probeRequests() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.probes...)
}

const appUpstreamFile = `# Managed by Nginx UI.
upstream app {
    zone app 64k;
    server 127.0.0.1:8080 weight=2;
}
`

const otherUpstreamFile = `upstream other {
    server 127.0.0.1:9090;
}
`

const luciSiteFile = `server {
    listen 80;
    location / {
        proxy_pass http://app;
    }
}

upstream ext {
    zone ext 32k;
    server 10.0.0.1:9000;
    server 10.0.0.2:9000 down;
}
`

// upstreamAgentFiles is the configuration the list, get and availability tests
// share.
func upstreamAgentFiles() map[string]string {
	return map[string]string{
		"sites-available/luci":         luciSiteFile,
		"conf.d/upstream-app.conf":     appUpstreamFile,
		"conf.d/upstream-other.conf":   otherUpstreamFile,
		"conf.d/unrelated-server.conf": "server {\n    listen 8081;\n}\n",
	}
}

func TestListUpstreamsFromAgent(t *testing.T) {
	agent, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	_ = agent
	node := newUpstreamTestNode(t, server.URL)

	list, err := ListUpstreams(context.Background(), node)
	require.NoError(t, err)
	assert.Equal(t, "/srv/nginx/conf.d", list.Dir)

	require.Len(t, list.Data, 2)
	assert.Equal(t, "app", list.Data[0].Name)
	assert.Equal(t, "other", list.Data[1].Name)
	assert.Equal(t, "/srv/nginx/conf.d/upstream-app.conf", list.Data[0].Path)
	assert.Contains(t, list.Data[0].Content, "server 127.0.0.1:8080 weight=2;")
	require.Len(t, list.Data[0].Servers, 1)
	assert.Equal(t, "127.0.0.1:8080", list.Data[0].Servers[0].Socket)
	assert.Equal(t, 2, *list.Data[0].Servers[0].Weight)
	require.Len(t, list.Data[0].References, 1)
	assert.Equal(t, managed.ReferenceSite, list.Data[0].References[0].Type)
	assert.Equal(t, "luci", list.Data[0].References[0].Name)
	assert.Empty(t, list.Data[1].References)

	// The site defines one upstream block outside the managed files.
	require.Len(t, list.External, 1)
	external := list.External[0]
	assert.Equal(t, "ext", external.Name)
	assert.Equal(t, "/srv/nginx/sites-available/luci", external.ConfigPath)
	assert.Equal(t, serverstate.SourceSite, external.Source.Type)
	assert.Equal(t, "luci", external.Source.Name)
	assert.Equal(t, "ext 32k", external.Zone)
	require.Len(t, external.Servers, 2)
	assert.Equal(t, "10.0.0.1:9000", external.Servers[0].Socket)
	assert.True(t, external.Servers[1].Down)
	assert.False(t, external.ReadOnly)
}

func TestGetUpstreamFromAgent(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	detail, err := GetUpstream(context.Background(), node, "app")
	require.NoError(t, err)
	assert.Equal(t, "app", detail.Name)
	assert.Contains(t, detail.Content, "upstream app")
	require.Len(t, detail.References, 1)

	_, err = GetUpstream(context.Background(), node, "missing")
	require.Error(t, err)
	assert.Equal(t, int32(40401), cosyErrorCode(err))
}

func TestGetUpstreamRejectsHandWrittenFile(t *testing.T) {
	files := map[string]string{
		"conf.d/upstream-hand.conf": "server {\n    listen 80;\n}\n",
	}
	_, server := newUpstreamFakeAgent(t, files)
	node := newUpstreamTestNode(t, server.URL)

	_, err := GetUpstream(context.Background(), node, "hand")
	require.Error(t, err)
	assert.Equal(t, int32(40904), cosyErrorCode(err), "a file matching the naming scheme but not the shape is not managed")
}

func TestCreateUpstreamAppliesManagedFile(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	// The API handler turns the zone switch on when the request omits it; the
	// internal function only normalizes what it is given.
	request := &managed.Upstream{
		Name:   "fresh",
		Method: managed.MethodRoundRobin,
		Zone:   true,
		Servers: []managed.Server{
			{Address: "127.0.0.1:7001"},
			{Address: "127.0.0.1:7002", Weight: intPtr(3)},
		},
	}
	detail, err := CreateUpstream(context.Background(), node, request)
	require.NoError(t, err)
	assert.Equal(t, "fresh", detail.Name)
	assert.Equal(t, "/srv/nginx/conf.d/upstream-fresh.conf", detail.Path)
	assert.Contains(t, detail.Content, "upstream fresh {")
	assert.Contains(t, detail.Content, "server 127.0.0.1:7002 weight=3;")
	assert.Empty(t, detail.References)
	assert.True(t, detail.Zone, "new groups default to a shared memory zone")
	assert.Equal(t, "64k", detail.ZoneSize)

	applies := fakeApplies(t, server)
	require.Len(t, applies, 1)
	require.Len(t, applies[0].Ops, 1)
	assert.Equal(t, "write", applies[0].Ops[0].Op)
	assert.Equal(t, "conf.d/upstream-fresh.conf", applies[0].Ops[0].Path)
	assert.Equal(t, "absent", applies[0].Ops[0].IfMatch)
	assert.Equal(t, "reload", applies[0].Apply)
	assert.Contains(t, applies[0].Ops[0].Content, "server 127.0.0.1:7001;")
}

// fakeApplies returns the apply requests the fake agent recorded for server.
func fakeApplies(t *testing.T, server *httptest.Server) []ApplyRequest {
	t.Helper()
	agent, ok := fakeAgentOf(server)
	require.True(t, ok, "the server is not a fake agent")
	return agent.applyRequests()
}

func fakeAgentOf(server *httptest.Server) (*fakeAgent, bool) {
	// httptest.Server keeps the handler it was created with; the concrete type
	// is the only way back to it.
	agent, ok := server.Config.Handler.(*fakeAgent)
	return agent, ok
}

func intPtr(value int) *int { return &value }

func TestCreateUpstreamRejectsExistingName(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	_, err := CreateUpstream(context.Background(), node, &managed.Upstream{
		Name:    "app",
		Servers: []managed.Server{{Address: "127.0.0.1:7001"}},
	})
	require.Error(t, err)
	assert.Equal(t, int32(40901), cosyErrorCode(err), "an existing managed file is a conflict")
}

func TestCreateUpstreamRejectsUpstreamDefinedElsewhere(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	_, err := CreateUpstream(context.Background(), node, &managed.Upstream{
		Name:    "ext",
		Servers: []managed.Server{{Address: "127.0.0.1:7001"}},
	})
	require.Error(t, err)
	assert.Equal(t, int32(40902), cosyErrorCode(err), "nginx rejects a duplicate upstream name, so the controller does")
}

func TestUpdateUpstreamAppliesWithCurrentDigest(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	detail, err := UpdateUpstream(context.Background(), node, &managed.Upstream{
		Name:    "app",
		Servers: []managed.Server{{Address: "127.0.0.1:8081"}},
	})
	require.NoError(t, err)
	assert.Contains(t, detail.Content, "server 127.0.0.1:8081;")

	applies := fakeApplies(t, server)
	require.Len(t, applies, 1)
	require.Len(t, applies[0].Ops, 1)
	assert.Equal(t, "conf.d/upstream-app.conf", applies[0].Ops[0].Path)
	assert.Equal(t, contentDigest(appUpstreamFile), applies[0].Ops[0].IfMatch,
		"the optimistic lock comes from the content the controller read")
	assert.Equal(t, "reload", applies[0].Apply)
}

func TestUpdateUpstreamRefusesHandWrittenFile(t *testing.T) {
	files := map[string]string{
		"conf.d/upstream-hand.conf": "server {\n    listen 80;\n}\n",
	}
	_, server := newUpstreamFakeAgent(t, files)
	node := newUpstreamTestNode(t, server.URL)

	_, err := UpdateUpstream(context.Background(), node, &managed.Upstream{
		Name:    "hand",
		Servers: []managed.Server{{Address: "127.0.0.1:7001"}},
	})
	require.Error(t, err)
	assert.Equal(t, int32(40904), cosyErrorCode(err))
	assert.Empty(t, fakeApplies(t, server), "a refused update must not reach the agent")
}

func TestDeleteUpstreamRefusesReferencedGroup(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	err := DeleteUpstream(context.Background(), node, "app")
	require.Error(t, err)
	assert.True(t, IsUpstreamInUse(err))
	assert.Contains(t, err.Error(), "luci")
	assert.Empty(t, fakeApplies(t, server))
}

func TestDeleteUpstreamRemovesUnreferencedGroup(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	require.NoError(t, DeleteUpstream(context.Background(), node, "other"))

	applies := fakeApplies(t, server)
	require.Len(t, applies, 1)
	require.Len(t, applies[0].Ops, 1)
	assert.Equal(t, "remove", applies[0].Ops[0].Op)
	assert.Equal(t, "conf.d/upstream-other.conf", applies[0].Ops[0].Path)
	assert.Equal(t, "reload", applies[0].Apply)
}

func TestPreviewUpstreamNeverTouchesAgent(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, map[string]string{})
	node := newUpstreamTestNode(t, server.URL)
	_ = node

	content, fileName, err := PreviewUpstream(&managed.Upstream{
		Name:    "preview",
		Servers: []managed.Server{{Address: "127.0.0.1:7001"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "upstream-preview.conf", fileName)
	assert.Contains(t, content, "upstream preview {")

	_, _, err = PreviewUpstream(&managed.Upstream{Name: "bad name"})
	require.Error(t, err)
	assert.Equal(t, int32(40001), cosyErrorCode(err))
}

func TestSetServerStateWritesOnlyTheDownToken(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	group, err := SetServerState(context.Background(), node, serverstate.Request{
		Upstream:   "ext",
		ConfigPath: "/srv/nginx/sites-available/luci",
		Address:    "10.0.0.1:9000",
		Enabled:    false,
	})
	require.NoError(t, err)
	assert.Equal(t, "ext", group.Name)
	require.Len(t, group.Servers, 2)
	assert.True(t, group.Servers[0].Down)
	assert.True(t, group.Servers[1].Down)

	applies := fakeApplies(t, server)
	require.Len(t, applies, 1)
	require.Len(t, applies[0].Ops, 1)
	op := applies[0].Ops[0]
	assert.Equal(t, "write", op.Op)
	assert.Equal(t, "sites-available/luci", op.Path)
	assert.Equal(t, contentDigest(luciSiteFile), op.IfMatch)
	assert.Contains(t, op.Content, "server 10.0.0.1:9000 down;")
	assert.NotContains(t, op.Content, "10.0.0.2:9000 down down")
}

func TestSetServerStateRejectsPathOutsideConfDir(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	_, err := SetServerState(context.Background(), node, serverstate.Request{
		Upstream:   "ext",
		ConfigPath: "/etc/passwd",
		Address:    "10.0.0.1:9000",
		Enabled:    false,
	})
	require.Error(t, err)
	var agentErr *Error
	require.ErrorAs(t, err, &agentErr)
	assert.Equal(t, http.StatusForbidden, agentErr.Status)
	assert.Empty(t, fakeApplies(t, server))
}

func TestConvertUpstreamAppliesBothFilesInOneTransaction(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	detail, err := ConvertUpstream(context.Background(), node, convert.Request{
		Site:     "luci",
		Upstream: "ext",
	})
	require.NoError(t, err)
	assert.Equal(t, "ext", detail.Name)
	assert.Equal(t, "/srv/nginx/conf.d/upstream-ext.conf", detail.Path)
	assert.Contains(t, detail.Content, "upstream ext {")

	applies := fakeApplies(t, server)
	require.Len(t, applies, 1, "the group and the site are one transaction")
	require.Len(t, applies[0].Ops, 2)
	assert.Equal(t, "conf.d/upstream-ext.conf", applies[0].Ops[0].Path)
	assert.Equal(t, "absent", applies[0].Ops[0].IfMatch)
	assert.Equal(t, "sites-available/luci", applies[0].Ops[1].Path)
	assert.Equal(t, contentDigest(luciSiteFile), applies[0].Ops[1].IfMatch)
	assert.NotContains(t, applies[0].Ops[1].Content, "upstream ext")
	assert.Contains(t, applies[0].Ops[1].Content, "proxy_pass http://app;")
	assert.Equal(t, "reload", applies[0].Apply)
}

func TestConvertUpstreamRejectsExistingGroup(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	// luci defines no upstream called app; app exists as a managed file, so a
	// conversion would duplicate the name.
	_, err := ConvertUpstream(context.Background(), node, convert.Request{
		Site:     "luci",
		Upstream: "app",
	})
	require.Error(t, err)
	assert.Equal(t, int32(40906), cosyErrorCode(err))
	assert.Empty(t, fakeApplies(t, server))
}

func TestUpstreamWriteMapsAgentFailures(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    int
		message string
	}{
		{
			name:    "conflict",
			status:  http.StatusConflict,
			body:    `{"message":"the file was modified concurrently"}`,
			want:    http.StatusConflict,
			message: "modified concurrently",
		},
		{
			name:    "nginx test failure",
			status:  http.StatusUnprocessableEntity,
			body:    `{"scope":"nginx","code":50000,"message":"nginx error: unexpected end of file"}`,
			want:    http.StatusUnprocessableEntity,
			message: "nginx error: unexpected end of file",
		},
		{
			name:    "busy",
			status:  http.StatusServiceUnavailable,
			body:    `{"message":"another apply is running"}`,
			want:    http.StatusServiceUnavailable,
			message: "another apply is running",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
			agent.applyStatus = tt.status
			agent.applyBody = tt.body
			node := newUpstreamTestNode(t, server.URL)

			_, err := CreateUpstream(context.Background(), node, &managed.Upstream{
				Name:    "fresh",
				Servers: []managed.Server{{Address: "127.0.0.1:7001"}},
			})
			requireAgentError(t, err, tt.want, tt.message)
		})
	}
}

func TestUpstreamReadMapsUnreachableAgent(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)
	server.Close()

	_, err := ListUpstreams(context.Background(), node)
	requireAgentError(t, err, http.StatusBadGateway, "is unreachable")
}

func TestUpstreamWriteMapsUnreachableAgentToUnknownOutcome(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	// Read the tree while the node is up, then take it down before the write.
	cfg, err := ReadAgentConfig(context.Background(), node)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	server.Close()

	err = applyFileWrite(context.Background(), node, "conf.d/upstream-app.conf", "upstream app {}", "absent", "reload")
	requireAgentError(t, err, http.StatusGatewayTimeout, "outcome is unknown")
}

func TestReadAgentConfigReadsOmittedContent(t *testing.T) {
	agent, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	// The site list omits content for luci; the controller must read it back
	// through GET /api/config instead of parsing an empty file.
	agent.mu.Lock()
	agent.files["sites-available/omitted"] = "upstream omitted { server 127.0.0.1:7009; }\n"
	agent.mu.Unlock()
	node := newUpstreamTestNode(t, server.URL)

	cfg, err := ReadAgentConfig(context.Background(), node)
	require.NoError(t, err)
	assert.Equal(t, "/srv/nginx", cfg.ConfDir)

	file, ok := cfg.File("sites-available/omitted")
	require.True(t, ok)
	assert.Contains(t, file.Content, "upstream omitted")
	assert.True(t, file.Site)
	assert.Equal(t, contentDigest(file.Content), file.SHA256)
}

func TestListUpstreamsSkipsUnparseableManagedFile(t *testing.T) {
	files := map[string]string{
		"conf.d/upstream-broken.conf": "server {\n    listen 80;\n}\n",
	}
	_, server := newUpstreamFakeAgent(t, files)
	node := newUpstreamTestNode(t, server.URL)

	list, err := ListUpstreams(context.Background(), node)
	require.NoError(t, err)
	assert.Empty(t, list.Data, "a hand-written file is not a managed group")
	assert.Empty(t, list.External, "and it holds no upstream block")
}

func TestAgentFileDigestMatchesSHA256(t *testing.T) {
	sum := sha256.Sum256([]byte(luciSiteFile))
	assert.Equal(t, hex.EncodeToString(sum[:]), contentDigest(luciSiteFile))
}

func TestApplyFileWriteMapsIfMatchConflict(t *testing.T) {
	_, server := newUpstreamFakeAgent(t, upstreamAgentFiles())
	node := newUpstreamTestNode(t, server.URL)
	ctx := context.Background()

	// A stale digest means another session wrote the file after the
	// controller read it.
	err := applyFileWrite(ctx, node, "conf.d/upstream-app.conf", "upstream app {}", contentDigest("stale"), "reload")
	requireAgentError(t, err, http.StatusConflict, "modified concurrently")

	// A create that expected the file to be absent conflicts with the
	// existing managed file.
	err = applyFileWrite(ctx, node, "conf.d/upstream-app.conf", "upstream app {}", "absent", "reload")
	requireAgentError(t, err, http.StatusConflict, "already exists")
}
