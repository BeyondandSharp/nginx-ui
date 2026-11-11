package sites

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/siteimport"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// fakeSiteImportActions records the local node import requests.
type fakeSiteImportActions struct {
	requests       []siteimport.ImportRequest
	site           siteimport.Site
	importErr      error
	entries        []siteimport.Entry
	inventoryErr   error
	inventoryCalls int

	inventoryAll      []agentapi.InventoryEntry
	inventoryAllErr   error
	inventoryAllCalls int

	snippetRequests []siteimport.SnippetImportRequest
	snippet         siteimport.Snippet
	snippetErr      error

	streamRequests []siteimport.StreamImportRequest
	stream         siteimport.Stream
	streamErr      error

	accessListRequests []siteimport.AccessListImportRequest
	accessList         siteimport.AccessList
	accessListErr      error
}

func (f *fakeSiteImportActions) Import(_ context.Context, request siteimport.ImportRequest) (siteimport.Site, error) {
	f.requests = append(f.requests, request)
	if f.importErr != nil {
		return siteimport.Site{}, f.importErr
	}
	return f.site, nil
}

func (f *fakeSiteImportActions) ImportSnippet(_ context.Context, request siteimport.SnippetImportRequest) (siteimport.Snippet, error) {
	f.snippetRequests = append(f.snippetRequests, request)
	if f.snippetErr != nil {
		return siteimport.Snippet{}, f.snippetErr
	}
	return f.snippet, nil
}

func (f *fakeSiteImportActions) ImportStream(_ context.Context, request siteimport.StreamImportRequest) (siteimport.Stream, error) {
	f.streamRequests = append(f.streamRequests, request)
	if f.streamErr != nil {
		return siteimport.Stream{}, f.streamErr
	}
	return f.stream, nil
}

func (f *fakeSiteImportActions) ImportAccessList(_ context.Context, request siteimport.AccessListImportRequest) (siteimport.AccessList, error) {
	f.accessListRequests = append(f.accessListRequests, request)
	if f.accessListErr != nil {
		return siteimport.AccessList{}, f.accessListErr
	}
	return f.accessList, nil
}

func (f *fakeSiteImportActions) Inventory(context.Context) ([]siteimport.Entry, error) {
	f.inventoryCalls++
	if f.inventoryErr != nil {
		return nil, f.inventoryErr
	}
	return f.entries, nil
}

func (f *fakeSiteImportActions) InventoryAll(context.Context) ([]agentapi.InventoryEntry, error) {
	f.inventoryAllCalls++
	if f.inventoryAllErr != nil {
		return nil, f.inventoryAllErr
	}
	return f.inventoryAll, nil
}

// fakeSiteImportSource serves a runtime node inventory and file payload.
type fakeSiteImportSource struct {
	inventory    *agentapi.Inventory
	payload      *agentapi.FilePayload
	inventoryErr error
	readErr      error
	readPaths    []string
}

func (f *fakeSiteImportSource) Inventory(context.Context) (*agentapi.Inventory, error) {
	if f.inventoryErr != nil {
		return nil, f.inventoryErr
	}
	return f.inventory, nil
}

func (f *fakeSiteImportSource) ReadNodeFile(_ context.Context, path string) (*agentapi.FilePayload, error) {
	f.readPaths = append(f.readPaths, path)
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.payload, nil
}

// useSiteImportSeams replaces the handler seams for one test and restores them.
func useSiteImportSeams(t *testing.T, actions siteImportActions, node *model.Node, source siteImportSource) {
	t.Helper()
	previousActions := siteImportModule
	previousTarget := siteImportTarget
	siteImportModule = actions
	siteImportTarget = func(*gin.Context) (*model.Node, siteImportSource, error) {
		return node, source, nil
	}
	t.Cleanup(func() {
		siteImportModule = previousActions
		siteImportTarget = previousTarget
	})
}

// serveSiteHandler runs one site import handler on a test context.
func serveSiteHandler(t *testing.T, handler gin.HandlerFunc, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	handler(context)
	return recorder
}

// siteImportContent is the file content the fake runtime node serves.
const siteImportContent = "server {\n    listen 8080;\n    server_name imported.example;\n}\n"

// newFakeSiteImportSource builds a runtime node source with one site entry.
func newFakeSiteImportSource() *fakeSiteImportSource {
	return &fakeSiteImportSource{
		inventory: &agentapi.Inventory{Entries: []agentapi.InventoryEntry{{
			Name:    "imported.example",
			Path:    "/remote/sites-available/imported.example",
			Kind:    "site",
			Enabled: true,
		}}},
		payload: &agentapi.FilePayload{Content: siteImportContent},
	}
}

func TestImportSiteUsesLocalNodeModule(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))

	// A controller database exists, but the handler must not write a site row
	// into it: the local node module owns the row.
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Site{}, &model.AccessList{}))
	previous := model.UseDB()
	model.Use(db)
	t.Cleanup(func() { model.Use(previous) })

	node := &model.Node{Model: model.Model{ID: 7}}
	source := newFakeSiteImportSource()
	actions := &fakeSiteImportActions{site: siteimport.Site{
		ID:          11,
		Path:        "/etc/nginx/sites-available/imported.example",
		NamespaceID: 5,
		Description: "imported from edge",
	}}
	useSiteImportSeams(t, actions, node, source)

	recorder := serveSiteHandler(t, ImportSite, http.MethodPost,
		`{"path":"/remote/sites-available/imported.example","description":"imported from edge","namespace_id":5}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Site struct {
			ID          uint64 `json:"id"`
			Path        string `json:"path"`
			NamespaceID uint64 `json:"namespace_id"`
			Description string `json:"description"`
			ManagedBy   string `json:"managed_by"`
		} `json:"site"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, uint64(11), response.Site.ID)
	require.Equal(t, "/etc/nginx/sites-available/imported.example", response.Site.Path)
	require.Equal(t, uint64(5), response.Site.NamespaceID)
	require.Equal(t, "imported from edge", response.Site.Description)
	require.Empty(t, response.Site.ManagedBy)
	require.Empty(t, response.Warnings)

	require.Equal(t, []string{"/remote/sites-available/imported.example"}, source.readPaths)
	require.Len(t, actions.requests, 1, "the local node import action runs once")
	require.Equal(t, siteimport.ImportRequest{
		Name:        "imported.example",
		Content:     siteImportContent,
		Enabled:     true,
		NamespaceID: 5,
		Description: "imported from edge",
		SyncNodeID:  7,
	}, actions.requests[0])

	var sites int64
	require.NoError(t, db.Model(&model.Site{}).Count(&sites).Error)
	require.Zero(t, sites, "the handler writes no controller site row")
}

func TestImportSiteMapsLocalNodeErrors(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 7}}
	cases := []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{
			name:   "ingress managed",
			err:    siteimport.ErrManagedByIngress,
			status: http.StatusConflict,
			want:   "site is managed by an ingress and cannot be imported",
		},
		{
			name:   "existing file conflict",
			err:    siteimport.ErrImportConflict,
			status: http.StatusConflict,
			want:   "a different site file already exists in the controller; resolve it before importing",
		},
		{
			name:   "invalid name",
			err:    siteimport.ErrInvalidName,
			status: http.StatusBadRequest,
			want:   "invalid site name",
		},
		{
			name:   "empty content",
			err:    siteimport.ErrInvalidContent,
			status: http.StatusBadRequest,
			want:   "site file is empty",
		},
		{
			name:   "module failure",
			err:    errors.New("module worker exited"),
			status: http.StatusInternalServerError,
			want:   "module worker exited",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			source := newFakeSiteImportSource()
			actions := &fakeSiteImportActions{importErr: test.err}
			useSiteImportSeams(t, actions, node, source)

			recorder := serveSiteHandler(t, ImportSite, http.MethodPost,
				`{"path":"/remote/sites-available/imported.example"}`)
			require.Equal(t, test.status, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.want)
		})
	}
}

func TestImportSiteRejectsInvalidEntryName(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 7}}
	source := &fakeSiteImportSource{
		inventory: &agentapi.Inventory{Entries: []agentapi.InventoryEntry{{
			Name: "..", Path: "/remote/sites-available/..", Kind: "site",
		}}},
		payload: &agentapi.FilePayload{Content: siteImportContent},
	}
	actions := &fakeSiteImportActions{}
	useSiteImportSeams(t, actions, node, source)

	recorder := serveSiteHandler(t, ImportSite, http.MethodPost,
		`{"path":"/remote/sites-available/.."}`)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "invalid site name")
	require.Empty(t, actions.requests)
}

func TestImportSiteRejectsFileOutsideInventory(t *testing.T) {
	source := newFakeSiteImportSource()
	actions := &fakeSiteImportActions{}
	useSiteImportSeams(t, actions, &model.Node{Model: model.Model{ID: 7}}, source)

	recorder := serveSiteHandler(t, ImportSite, http.MethodPost,
		`{"path":"/remote/sites-available/missing.example"}`)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "file is not in the node inventory")
	require.Empty(t, source.readPaths)
}

func TestImportSiteRequiresRuntimeNode(t *testing.T) {
	actions := &fakeSiteImportActions{}
	useSiteImportSeams(t, actions, nil, nil)

	recorder := serveSiteHandler(t, ImportSite, http.MethodPost,
		`{"path":"/remote/sites-available/imported.example"}`)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "select a runtime node before importing")
	require.Empty(t, actions.requests)
}

func TestGetSiteInventoryUsesLocalNodeModule(t *testing.T) {
	actions := &fakeSiteImportActions{entries: []siteimport.Entry{{
		Name: "example.com", Path: "/etc/nginx/sites-available/example.com",
		Enabled: true, Kind: "site",
	}}}
	useSiteImportSeams(t, actions, nil, nil)

	recorder := serveSiteHandler(t, GetSiteInventory, http.MethodGet, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Entries []siteimport.Entry `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, actions.entries, response.Entries)
	require.Equal(t, 1, actions.inventoryCalls)
}

func TestGetNodeInventoryUsesLocalNodeModule(t *testing.T) {
	entries := []agentapi.InventoryEntry{
		{Name: "example.com", Path: "/etc/nginx/sites-available/example.com", Kind: "site", Enabled: true, Size: 24, Mode: "0644"},
		{Name: "example.pem", Path: "/etc/nginx/ssl/example.pem", Kind: "certificate", Enabled: true},
	}
	actions := &fakeSiteImportActions{inventoryAll: entries}
	useSiteImportSeams(t, actions, nil, nil)

	recorder := serveSiteHandler(t, GetNodeInventory, http.MethodGet, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Entries []agentapi.InventoryEntry `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, entries, response.Entries)
	require.Equal(t, 1, actions.inventoryAllCalls)
	require.Zero(t, actions.inventoryCalls, "the site-only inventory is not used")
}

func TestGetNodeInventoryMapsLocalNodeError(t *testing.T) {
	actions := &fakeSiteImportActions{inventoryAllErr: errors.New("module worker exited")}
	useSiteImportSeams(t, actions, nil, nil)

	recorder := serveSiteHandler(t, GetNodeInventory, http.MethodGet, "")
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "module worker exited")
}

func TestGetNodeInventoryKeepsRuntimeAgentInventory(t *testing.T) {
	entries := []agentapi.InventoryEntry{
		{Name: "example.com", Path: "/remote/sites-available/example.com", Kind: "site", Enabled: true},
		{Name: "app.conf", Path: "/remote/streams-available/app.conf", Kind: "stream", Enabled: false},
		{Name: "example.pem", Path: "/remote/ssl/example.pem", Kind: "certificate", Enabled: true},
	}
	source := &fakeSiteImportSource{inventory: &agentapi.Inventory{Entries: entries}}
	actions := &fakeSiteImportActions{}
	useSiteImportSeams(t, actions, &model.Node{Model: model.Model{ID: 7}}, source)

	recorder := serveSiteHandler(t, GetNodeInventory, http.MethodGet, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Entries []agentapi.InventoryEntry `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, entries, response.Entries)
	require.Zero(t, actions.inventoryAllCalls, "a runtime node is read through the agent")
}

func TestGetSiteInventoryKeepsRuntimeAgentInventory(t *testing.T) {
	source := &fakeSiteImportSource{inventory: &agentapi.Inventory{Entries: []agentapi.InventoryEntry{
		{Name: "example.com", Path: "/remote/sites-available/example.com", Kind: "site", Enabled: true},
		{Name: "app.conf", Path: "/remote/streams-available/app.conf", Kind: "stream", Enabled: true},
	}}}
	actions := &fakeSiteImportActions{}
	useSiteImportSeams(t, actions, &model.Node{Model: model.Model{ID: 7}}, source)

	recorder := serveSiteHandler(t, GetSiteInventory, http.MethodGet, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Entries []struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Entries, 1, "the site inventory keeps only site entries")
	require.Equal(t, "example.com", response.Entries[0].Name)
	require.Equal(t, "site", response.Entries[0].Kind)
	require.Zero(t, actions.inventoryCalls, "a runtime node is read through the agent")
}
