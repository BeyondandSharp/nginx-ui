//go:build unembed

package router

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type dispatchRecorder struct {
	statusCalls int
	status      agentapi.ModuleState
	statusOK    bool
	seeds       int
	seedErr     error
	runs        int
	runResult   string
	runErr      error
	action      string
	name        string
	params      []map[string]any
	order       []string
}

func (r *dispatchRecorder) exec(_ context.Context, _ *model.Node, _ *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	r.runs++
	r.name = name
	r.action = action
	r.params = append(r.params, params)
	r.order = append(r.order, "run")
	if r.runErr != nil {
		return nil, r.runErr
	}
	if r.runResult == "" {
		return []byte(`{"ok":true,"status":200,"content_type":"application/json; charset=utf-8","body":"{}"}`), nil
	}
	return []byte(r.runResult), nil
}

func (r *dispatchRecorder) readStatus(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string) (agentapi.ModuleState, bool) {
	r.statusCalls++
	if !r.statusOK {
		return agentapi.ModuleState{}, false
	}
	return r.status, true
}

func (r *dispatchRecorder) seed(_ context.Context, _ *model.Node, _ *agentclient.Client) error {
	r.seeds++
	r.order = append(r.order, "seed")
	return r.seedErr
}

func installedStatus() agentapi.ModuleState {
	return agentapi.ModuleState{Name: nodeseed.ModuleName, Installed: true, Enabled: true, Active: true}
}

func newTestDispatcher(recorder *dispatchRecorder, strict bool) *nginxManagementNodeDispatcher {
	return &nginxManagementNodeDispatcher{
		run:    recorder.exec,
		status: recorder.readStatus,
		seed:   recorder.seed,
		strict: func() bool { return strict },
	}
}

func runtimeTestNode() *model.Node {
	return &model.Node{
		Model: model.Model{ID: 7},
		Name:  "runtime-test",
		URL:   "http://127.0.0.1:1",
		Kind:  model.NodeKindRuntime,
	}
}

// serveDispatch registers one route on a private engine so c.FullPath() is the
// registered pattern, exactly like the production router. The prepare hook
// models the group middleware (runtime node selection, caller and principal).
func serveDispatch(
	t *testing.T,
	dispatcher *nginxManagementNodeDispatcher,
	method, pattern, requestPath string,
	body string,
	node *model.Node,
	prepare func(*gin.Context),
	fallback gin.HandlerFunc,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if node != nil {
			nodecontext.Set(c, node)
		}
		if prepare != nil {
			prepare(c)
		}
		c.Next()
	})
	engine.Handle(method, pattern, func(c *gin.Context) {
		dispatcher.serveRoute(c, fallback)
	})
	request := httptest.NewRequest(method, requestPath, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func decisionFor(t *testing.T, dispatcher *nginxManagementNodeDispatcher, method, pattern, requestPath string, node *model.Node) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if node != nil {
			nodecontext.Set(c, node)
		}
		c.Next()
	})
	decision := "none"
	engine.Handle(method, pattern, func(c *gin.Context) {
		value, _, _, err := dispatcher.decide(c)
		if err != nil {
			decision = "error"
			return
		}
		switch value {
		case nginxManagementDispatchLocalNode:
			decision = "local-node"
		case nginxManagementDispatchLocal:
			decision = "local"
		case nginxManagementDispatchNode:
			decision = "node"
		case nginxManagementDispatchFallback:
			decision = "fallback"
		case nginxManagementDispatchConflict:
			decision = "conflict"
		}
	})
	request := httptest.NewRequest(method, requestPath, nil)
	engine.ServeHTTP(httptest.NewRecorder(), request)
	return decision
}

func TestNginxManagementNodeDispatchDecisionMatrix(t *testing.T) {
	tests := []struct {
		name       string
		node       *model.Node
		method     string
		pattern    string
		request    string
		status     agentapi.ModuleState
		statusOK   bool
		strict     bool
		want       string
		wantStatus int
	}{
		{
			name:   "local full core without the module keeps the artifact",
			method: http.MethodGet, pattern: "/api/sites", request: "/api/sites",
			want: "local", wantStatus: 1,
		},
		{
			name:   "local full core uses the node module when installed",
			method: http.MethodGet, pattern: "/api/sites", request: "/api/sites",
			status: installedStatus(), statusOK: true,
			want: "local-node", wantStatus: 1,
		},
		{
			name:   "local certificate import stays on the controller",
			method: http.MethodPost, pattern: "/api/certificate_import", request: "/api/certificate_import",
			status: installedStatus(), statusOK: true,
			want: "local", wantStatus: 0,
		},
		{
			name: "runtime node with the module installed",
			node: runtimeTestNode(), method: http.MethodGet, pattern: "/api/sites", request: "/api/sites",
			status: installedStatus(), statusOK: true, strict: true,
			want: "node", wantStatus: 1,
		},
		{
			name: "runtime node without the module is strict",
			node: runtimeTestNode(), method: http.MethodGet, pattern: "/api/sites", request: "/api/sites",
			statusOK: false, strict: true,
			want: "conflict", wantStatus: 1,
		},
		{
			name: "runtime node without the module falls back when not strict",
			node: runtimeTestNode(), method: http.MethodGet, pattern: "/api/sites", request: "/api/sites",
			statusOK: false, strict: false,
			want: "fallback", wantStatus: 1,
		},
		{
			name: "installed but disabled module is strict",
			node: runtimeTestNode(), method: http.MethodGet, pattern: "/api/sites", request: "/api/sites",
			status: agentapi.ModuleState{Installed: true, Enabled: false}, statusOK: true, strict: true,
			want: "conflict", wantStatus: 1,
		},
		{
			name: "https onboarding check stays local",
			node: runtimeTestNode(), method: http.MethodPost, pattern: "/api/sites/:name/https/check",
			request: "/api/sites/example.com/https/check",
			status:  installedStatus(), statusOK: true, strict: true,
			want: "fallback", wantStatus: 0,
		},
		{
			name: "certificate import stays local",
			node: runtimeTestNode(), method: http.MethodPost, pattern: "/api/certificate_import",
			request: "/api/certificate_import",
			status:  installedStatus(), statusOK: true, strict: true,
			want: "fallback", wantStatus: 0,
		},
		{
			name: "auto cert stays local",
			node: runtimeTestNode(), method: http.MethodPost, pattern: "/api/auto_cert/:name",
			request: "/api/auto_cert/example.com",
			status:  installedStatus(), statusOK: true, strict: true,
			want: "fallback", wantStatus: 0,
		},
		{
			name: "ingress reads stay local",
			node: runtimeTestNode(), method: http.MethodGet, pattern: "/api/ingresses", request: "/api/ingresses",
			status: installedStatus(), statusOK: true, strict: true,
			want: "fallback", wantStatus: 0,
		},
		{
			name: "agent inventory reads stay local",
			node: runtimeTestNode(), method: http.MethodGet, pattern: "/api/site_inventory", request: "/api/site_inventory",
			status: installedStatus(), statusOK: true, strict: true,
			want: "fallback", wantStatus: 0,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := &dispatchRecorder{status: test.status, statusOK: test.statusOK}
			dispatcher := newTestDispatcher(recorder, test.strict)
			got := decisionFor(t, dispatcher, test.method, test.pattern, test.request, test.node)
			require.Equal(t, test.want, got)
			require.Equal(t, test.wantStatus, recorder.statusCalls)
		})
	}
}

func TestNginxManagementNodeDispatchMapsRequestAndResponse(t *testing.T) {
	recorder := &dispatchRecorder{
		status:    installedStatus(),
		statusOK:  true,
		runResult: `{"ok":true,"status":201,"content_type":"text/plain; charset=utf-8","headers":{"X-Node-Result":"yes"},"body":"created"}`,
	}
	dispatcher := newTestDispatcher(recorder, true)
	fallbackCalled := false
	fallback := func(*gin.Context) { fallbackCalled = true }

	response := serveDispatch(t, dispatcher, http.MethodPost, "/api/sites/:name", "/api/sites/example.com?force=1",
		`{"content":"server {}"}`, runtimeTestNode(), func(c *gin.Context) {
			c.Set("user", &model.User{Model: model.Model{ID: 42}})
			c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
				Name: "test", Scopes: []string{model.APITokenScopeRead},
			})
		}, fallback)

	require.False(t, fallbackCalled, "a dispatched request must not reach the controller fallback")
	require.Equal(t, http.StatusCreated, response.Code)
	require.Equal(t, "text/plain; charset=utf-8", response.Header().Get("Content-Type"))
	require.Equal(t, "yes", response.Header().Get("X-Node-Result"))
	require.Equal(t, "created", response.Body.String())

	require.Equal(t, 1, recorder.runs)
	require.Equal(t, nodeseed.ModuleName, recorder.name)
	require.Equal(t, nodeseed.ActionHTTP, recorder.action)
	params := recorder.params[0]
	require.Equal(t, http.MethodPost, params["method"])
	require.Equal(t, "/api/sites/example.com", params["path"])
	require.Equal(t, "force=1", params["query"])
	require.Equal(t, `{"content":"server {}"}`, params["body"])
	require.Equal(t, true, params["read_only_token"])
	require.Equal(t, uint64(42), params["user"])
	require.Equal(t, "7", params["node_key"], "node_key is the decimal controller node id")
}

func TestNginxManagementNodeDispatchWritesBinaryBody(t *testing.T) {
	binary := []byte{0x00, 0x01, 0xfe, 0xff}
	recorder := &dispatchRecorder{
		status:   installedStatus(),
		statusOK: true,
		runResult: strings.Replace(
			`{"ok":true,"status":200,"content_type":"application/octet-stream","body":"PLACEHOLDER","base64":true}`,
			"PLACEHOLDER", base64.StdEncoding.EncodeToString(binary), 1),
	}
	dispatcher := newTestDispatcher(recorder, true)

	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/snippets/:file", "/api/snippets/binary.bin",
		"", runtimeTestNode(), nil, func(*gin.Context) { t.Fatal("fallback must not run") })

	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "application/octet-stream", response.Header().Get("Content-Type"))
	require.Equal(t, binary, response.Body.Bytes())
}

func TestNginxManagementNodeDispatchFailureEnvelope(t *testing.T) {
	recorder := &dispatchRecorder{
		status:    installedStatus(),
		statusOK:  true,
		runResult: `{"ok":false,"error":"node database is unavailable"}`,
	}
	dispatcher := newTestDispatcher(recorder, true)
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil,
		func(*gin.Context) { t.Fatal("fallback must not run") })
	require.Equal(t, http.StatusBadGateway, response.Code)
	require.Contains(t, response.Body.String(), "node database is unavailable")
}

func TestNginxManagementNodeDispatchRunError(t *testing.T) {
	recorder := &dispatchRecorder{status: installedStatus(), statusOK: true, runErr: errors.New("agent offline")}
	dispatcher := newTestDispatcher(recorder, true)
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil,
		func(*gin.Context) { t.Fatal("fallback must not run") })
	require.Equal(t, http.StatusBadGateway, response.Code)
	require.Contains(t, response.Body.String(), "agent offline")
}

func TestNginxManagementNodeDispatchSeedsBeforeFirstRequest(t *testing.T) {
	recorder := &dispatchRecorder{status: installedStatus(), statusOK: true}
	dispatcher := newTestDispatcher(recorder, true)
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil, nil)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, []string{"seed", "run"}, recorder.order, "the node database is seeded before the request is forwarded")
}

func TestNginxManagementNodeDispatchSeedFailureStopsTheRequest(t *testing.T) {
	recorder := &dispatchRecorder{status: installedStatus(), statusOK: true, seedErr: errors.New("seed rejected")}
	dispatcher := newTestDispatcher(recorder, true)
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil, nil)
	require.Equal(t, http.StatusBadGateway, response.Code)
	require.Contains(t, response.Body.String(), "seed rejected")
	require.Zero(t, recorder.runs, "a failed seed must not forward the request")
}

// TestNginxManagementNodeDispatchServesLocalNode proves the local full core
// forwards to its local node module with node key 0 after the local seed.
func TestNginxManagementNodeDispatchServesLocalNode(t *testing.T) {
	recorder := &dispatchRecorder{status: installedStatus(), statusOK: true}
	dispatcher := newTestDispatcher(recorder, true)
	seedLocalCalls := 0
	dispatcher.seedLocal = func(context.Context) error {
		seedLocalCalls++
		return nil
	}
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", nil, nil,
		func(*gin.Context) { t.Fatal("the local fallback must not run when the module is installed") })

	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, 1, seedLocalCalls, "the local node database is seeded before the request")
	require.Equal(t, 1, recorder.runs)
	require.Equal(t, nodeseed.ModuleName, recorder.name)
	require.Equal(t, nodeseed.ActionHTTP, recorder.action)
	require.Equal(t, "0", recorder.params[0]["node_key"], "the local node key is 0")
}

// TestNginxManagementNodeDispatchDoesNotWriteControllerDB proves a dispatched
// request performs no controller database write: the seed builder only reads,
// the controller never records a marker row, and the write callback counts
// nothing.
func TestNginxManagementNodeDispatchDoesNotWriteControllerDB(t *testing.T) {
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "nginx-management-dispatch-test"
	t.Cleanup(func() { settings.CryptoSettings.Secret = originalSecret })

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Namespace{}, &model.Site{}, &model.Stream{},
		&model.AccessList{}, &model.UpstreamConfig{}, &model.Cert{},
	))
	model.Use(db)
	t.Cleanup(func() { model.Use(nil) })

	require.NoError(t, db.Create(&model.Site{Path: "sites-available/target", SyncNodeIDs: []uint64{7}}).Error)

	var writes atomic.Int64
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:count-create",
		func(*gorm.DB) { writes.Add(1) }))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:count-update",
		func(*gorm.DB) { writes.Add(1) }))
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:count-delete",
		func(*gorm.DB) { writes.Add(1) }))

	var seedPayload map[string]any
	seedRunner := nodeseed.RunnerFunc(func(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
		switch action {
		case nodeseed.ActionStatus:
			return []byte(`{"ok":true,"counts":{"sites":0}}`), nil
		case nodeseed.ActionSeed:
			seedPayload = params
			return []byte(`{"ok":true,"created":1}`), nil
		default:
			return nil, errors.New("unexpected action " + action)
		}
	})
	ensurer := nodeseed.NewEnsurer(seedRunner)

	httpRecorder := &dispatchRecorder{
		status:    installedStatus(),
		statusOK:  true,
		runResult: `{"ok":true,"status":200,"content_type":"application/json; charset=utf-8","body":"{"data":[]}"}`,
	}
	dispatcher := &nginxManagementNodeDispatcher{
		run:    httpRecorder.exec,
		status: httpRecorder.readStatus,
		seed:   ensurer.EnsureNodeSeeded,
		strict: func() bool { return true },
	}

	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil,
		func(*gin.Context) { t.Fatal("fallback must not run") })
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, int64(0), writes.Load(), "a dispatched request must not write the controller database")

	var count int64
	require.NoError(t, db.Model(&model.Site{}).Count(&count).Error)
	require.EqualValues(t, 1, count)

	require.NotNil(t, seedPayload)
	require.Equal(t, "7", seedPayload["node_key"])
	sites, ok := seedPayload["sites"].([]*model.Site)
	require.True(t, ok)
	require.Len(t, sites, 1, "the seed payload carries the targeted controller site")
}

func TestNginxManagementNodeStrictFromEnvironment(t *testing.T) {
	for _, value := range []string{"", "1", "true", "yes"} {
		t.Setenv(nginxManagementNodeStrictEnv, value)
		require.True(t, nginxManagementNodeStrict(), "%q must keep the strict policy", value)
	}
	for _, value := range []string{"0", "false", "off", "no", "FALSE"} {
		t.Setenv(nginxManagementNodeStrictEnv, value)
		require.False(t, nginxManagementNodeStrict(), "%q must enable the controller fallback", value)
	}
}

func TestNginxManagementNodeStrictConflictResponse(t *testing.T) {
	recorder := &dispatchRecorder{statusOK: false}
	dispatcher := newTestDispatcher(recorder, true)
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil, nil)
	require.Equal(t, http.StatusConflict, response.Code)
	require.Contains(t, response.Body.String(), nodeseed.ModuleName)
	require.Contains(t, response.Body.String(), nginxManagementNodeStrictEnv)
	require.Zero(t, recorder.runs)
}

func TestNginxManagementNodeRawJSONFallback(t *testing.T) {
	recorder := &dispatchRecorder{
		status:    installedStatus(),
		statusOK:  true,
		runResult: `{"data":[]}`,
	}
	dispatcher := newTestDispatcher(recorder, true)
	response := serveDispatch(t, dispatcher, http.MethodGet, "/api/sites", "/api/sites", "", runtimeTestNode(), nil, nil)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "application/json; charset=utf-8", response.Header().Get("Content-Type"))
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Contains(t, payload, "data")
}
