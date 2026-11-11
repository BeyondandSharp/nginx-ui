package sites

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/siteimport"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// resourceImportAccessListContent is a rendered access list with a flattened
// reference marker, as the source node serves it.
const resourceImportAccessListContent = "# Managed by Nginx UI: access list \"Office\" (office).\n" +
	"# Changes made to this file are overwritten when the list is saved in Nginx UI.\n" +
	"# >>> expanded from deny-list\n" +
	"allow 10.0.0.0/8; # LAN\n" +
	"deny all;\n"

// resourceImportAccessListRules is the rule set parseAccessList derives from
// the rendered content.
var resourceImportAccessListRules = []model.AccessRule{{
	Type: model.AccessRuleAllow, Value: "10.0.0.0/8", Note: "LAN",
}}

// useControllerConfigDir points the controller nginx tree at a temporary
// directory so a handler test can prove the handler writes no file.
func useControllerConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	previous := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = dir
	t.Cleanup(func() { settings.NginxSettings.ConfigDir = previous })
	return dir
}

// useControllerTestDB installs a controller database the handler tests can
// count rows in.
func useControllerTestDB(t *testing.T, models ...any) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(models...))
	previous := model.UseDB()
	model.Use(db)
	t.Cleanup(func() { model.Use(previous) })
	return db
}

// useModuleAuditTempPath keeps the module audit trail out of the repository.
func useModuleAuditTempPath(t *testing.T) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
}

// newInventorySource builds a runtime node source with one inventory entry.
func newInventorySource(kind, name, path, content string, enabled bool) *fakeSiteImportSource {
	return &fakeSiteImportSource{
		inventory: &agentapi.Inventory{Entries: []agentapi.InventoryEntry{{
			Name: name, Path: path, Kind: kind, Enabled: enabled,
		}}},
		payload: &agentapi.FilePayload{Content: content},
	}
}

func TestImportSnippetUsesLocalNodeModule(t *testing.T) {
	useModuleAuditTempPath(t)
	configDir := useControllerConfigDir(t)
	const content = "# imported snippet\n"
	source := newInventorySource("snippet", "imported.conf", "/remote/snippets/imported.conf", content, false)
	actions := &fakeSiteImportActions{snippet: siteimport.Snippet{Name: "imported.conf"}}
	useSiteImportSeams(t, actions, nil, source)

	recorder := serveSiteHandler(t, ImportSnippet, http.MethodPost,
		`{"path":"/remote/snippets/imported.conf"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Name     string   `json:"name"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, "imported.conf", response.Name)
	require.Empty(t, response.Warnings)

	require.Equal(t, []string{"/remote/snippets/imported.conf"}, source.readPaths)
	require.Equal(t, []siteimport.SnippetImportRequest{{
		Name:    "imported.conf",
		Content: content,
	}}, actions.snippetRequests)

	// The controller writes no snippet file: the local node module does.
	require.NoFileExists(t, filepath.Join(configDir, "snippets", "imported.conf"))
	require.NoDirExists(t, filepath.Join(configDir, "snippets"))
}

func TestImportSnippetMapsLocalNodeErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{
			name: "invalid name", err: siteimport.ErrInvalidSnippetName,
			status: http.StatusBadRequest, want: "invalid snippet name",
		},
		{
			name: "empty content", err: siteimport.ErrInvalidSnippetContent,
			status: http.StatusBadRequest, want: "snippet file is empty",
		},
		{
			name: "existing file conflict", err: siteimport.ErrSnippetImportConflict,
			status: http.StatusConflict, want: "a different snippet file already exists in the controller",
		},
		{
			name: "module failure", err: errors.New("module worker exited"),
			status: http.StatusInternalServerError, want: "module worker exited",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			source := newInventorySource("snippet", "imported.conf", "/remote/snippets/imported.conf", "# imported\n", false)
			actions := &fakeSiteImportActions{snippetErr: test.err}
			useSiteImportSeams(t, actions, nil, source)

			recorder := serveSiteHandler(t, ImportSnippet, http.MethodPost,
				`{"path":"/remote/snippets/imported.conf"}`)
			require.Equal(t, test.status, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.want)
		})
	}
}

func TestImportSnippetRejectsMissingInventoryAndRuntimeNode(t *testing.T) {
	t.Run("file outside inventory", func(t *testing.T) {
		source := newInventorySource("snippet", "imported.conf", "/remote/snippets/imported.conf", "# imported\n", false)
		actions := &fakeSiteImportActions{}
		useSiteImportSeams(t, actions, nil, source)

		recorder := serveSiteHandler(t, ImportSnippet, http.MethodPost,
			`{"path":"/remote/snippets/missing.conf"}`)
		require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "file is not in the node inventory")
		require.Empty(t, source.readPaths)
		require.Empty(t, actions.snippetRequests)
	})

	t.Run("no runtime node", func(t *testing.T) {
		actions := &fakeSiteImportActions{}
		useSiteImportSeams(t, actions, nil, nil)

		recorder := serveSiteHandler(t, ImportSnippet, http.MethodPost,
			`{"path":"/remote/snippets/imported.conf"}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "select a runtime node before importing")
		require.Empty(t, actions.snippetRequests)
	})
}

func TestImportStreamUsesLocalNodeModule(t *testing.T) {
	useModuleAuditTempPath(t)
	configDir := useControllerConfigDir(t)
	db := useControllerTestDB(t, &model.Stream{})
	const content = "server {\n    listen 9100;\n    proxy_pass 127.0.0.1:8081;\n}\n"

	source := newInventorySource("stream", "imported.conf", "/remote/streams-available/imported.conf", content, true)
	actions := &fakeSiteImportActions{stream: siteimport.Stream{
		ID:          9,
		Path:        "/etc/nginx/streams-available/imported.conf",
		NamespaceID: 5,
	}}
	useSiteImportSeams(t, actions, &model.Node{Model: model.Model{ID: 7}}, source)

	recorder := serveSiteHandler(t, ImportStream, http.MethodPost,
		`{"path":"/remote/streams-available/imported.conf"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Stream struct {
			ID          uint64 `json:"id"`
			Path        string `json:"path"`
			NamespaceID uint64 `json:"namespace_id"`
		} `json:"stream"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, uint64(9), response.Stream.ID)
	require.Equal(t, "/etc/nginx/streams-available/imported.conf", response.Stream.Path)
	require.Equal(t, uint64(5), response.Stream.NamespaceID)
	require.Empty(t, response.Warnings)

	require.Equal(t, []string{"/remote/streams-available/imported.conf"}, source.readPaths)
	require.Equal(t, []siteimport.StreamImportRequest{{
		Name:       "imported.conf",
		Content:    content,
		Enabled:    true,
		SyncNodeID: 7,
	}}, actions.streamRequests)

	// The controller writes no stream file and no controller stream row.
	require.NoFileExists(t, filepath.Join(configDir, "streams-available", "imported.conf"))
	var streams int64
	require.NoError(t, db.Model(&model.Stream{}).Count(&streams).Error)
	require.Zero(t, streams)
}

func TestImportStreamMapsLocalNodeErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{
			name: "invalid name", err: siteimport.ErrInvalidStreamName,
			status: http.StatusBadRequest, want: "invalid stream name",
		},
		{
			name: "empty content", err: siteimport.ErrInvalidStreamContent,
			status: http.StatusBadRequest, want: "stream file is empty",
		},
		{
			name: "existing file conflict", err: siteimport.ErrStreamImportConflict,
			status: http.StatusConflict, want: "a different stream file already exists in the controller",
		},
		{
			name: "module failure", err: errors.New("module worker exited"),
			status: http.StatusInternalServerError, want: "module worker exited",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			source := newInventorySource("stream", "imported.conf", "/remote/streams-available/imported.conf", "server {}\n", false)
			actions := &fakeSiteImportActions{streamErr: test.err}
			useSiteImportSeams(t, actions, &model.Node{Model: model.Model{ID: 7}}, source)

			recorder := serveSiteHandler(t, ImportStream, http.MethodPost,
				`{"path":"/remote/streams-available/imported.conf"}`)
			require.Equal(t, test.status, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.want)
		})
	}
}

func TestImportStreamRejectsMissingInventoryAndRuntimeNode(t *testing.T) {
	t.Run("file outside inventory", func(t *testing.T) {
		source := newInventorySource("stream", "imported.conf", "/remote/streams-available/imported.conf", "server {}\n", false)
		actions := &fakeSiteImportActions{}
		useSiteImportSeams(t, actions, &model.Node{Model: model.Model{ID: 7}}, source)

		recorder := serveSiteHandler(t, ImportStream, http.MethodPost,
			`{"path":"/remote/streams-available/missing.conf"}`)
		require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "file is not in the node inventory")
		require.Empty(t, source.readPaths)
		require.Empty(t, actions.streamRequests)
	})

	t.Run("no runtime node", func(t *testing.T) {
		actions := &fakeSiteImportActions{}
		useSiteImportSeams(t, actions, nil, nil)

		recorder := serveSiteHandler(t, ImportStream, http.MethodPost,
			`{"path":"/remote/streams-available/imported.conf"}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "select a runtime node before importing")
		require.Empty(t, actions.streamRequests)
	})
}

func TestImportAccessListUsesLocalNodeModule(t *testing.T) {
	useModuleAuditTempPath(t)
	configDir := useControllerConfigDir(t)
	db := useControllerTestDB(t, &model.AccessList{})

	source := newInventorySource("access_list", "office.conf", "/remote/nginx-ui/access/office.conf",
		resourceImportAccessListContent, false)
	actions := &fakeSiteImportActions{accessList: siteimport.AccessList{
		ID:       4,
		Name:     "Office",
		Slug:     "office",
		Fallback: model.AccessFallbackDeny,
		Rules:    resourceImportAccessListRules,
	}}
	useSiteImportSeams(t, actions, nil, source)

	recorder := serveSiteHandler(t, ImportAccessList, http.MethodPost,
		`{"path":"/remote/nginx-ui/access/office.conf"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		AccessList struct {
			ID       uint64             `json:"id"`
			Name     string             `json:"name"`
			Slug     string             `json:"slug"`
			Fallback string             `json:"fallback"`
			Rules    []model.AccessRule `json:"rules"`
		} `json:"access_list"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, uint64(4), response.AccessList.ID)
	require.Equal(t, "Office", response.AccessList.Name)
	require.Equal(t, "office", response.AccessList.Slug)
	require.Equal(t, model.AccessFallbackDeny, response.AccessList.Fallback)
	require.Equal(t, resourceImportAccessListRules, response.AccessList.Rules)
	require.Len(t, response.Warnings, 1, "flattened references are reported")
	require.Contains(t, response.Warnings[0], "flattened")

	require.Equal(t, []siteimport.AccessListImportRequest{{
		Slug:     "office",
		Content:  resourceImportAccessListContent,
		Name:     "Office",
		Fallback: model.AccessFallbackDeny,
		Rules:    resourceImportAccessListRules,
	}}, actions.accessListRequests)

	// The controller writes no access-list file and no controller row.
	require.NoFileExists(t, filepath.Join(configDir, "nginx-ui", "access", "office.conf"))
	var lists int64
	require.NoError(t, db.Model(&model.AccessList{}).Count(&lists).Error)
	require.Zero(t, lists)
}

func TestImportAccessListMapsLocalNodeErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{
			name: "invalid slug", err: siteimport.ErrAccessListInvalidSlug,
			status: http.StatusBadRequest, want: "access list file name is not a valid slug",
		},
		{
			name: "empty content", err: siteimport.ErrAccessListInvalidContent,
			status: http.StatusBadRequest, want: "access list file is empty",
		},
		{
			name: "existing file or row conflict", err: siteimport.ErrAccessListImportConflict,
			status: http.StatusConflict, want: "an access list with this slug already exists in the controller",
		},
		{
			name: "module failure", err: errors.New("module worker exited"),
			status: http.StatusInternalServerError, want: "module worker exited",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			source := newInventorySource("access_list", "office.conf", "/remote/nginx-ui/access/office.conf",
				resourceImportAccessListContent, false)
			actions := &fakeSiteImportActions{accessListErr: test.err}
			useSiteImportSeams(t, actions, nil, source)

			recorder := serveSiteHandler(t, ImportAccessList, http.MethodPost,
				`{"path":"/remote/nginx-ui/access/office.conf"}`)
			require.Equal(t, test.status, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.want)
		})
	}
}

func TestImportAccessListRejectsUnsupportedContent(t *testing.T) {
	source := newInventorySource("access_list", "office.conf", "/remote/nginx-ui/access/office.conf",
		"not a rule\n", false)
	actions := &fakeSiteImportActions{}
	useSiteImportSeams(t, actions, nil, source)

	recorder := serveSiteHandler(t, ImportAccessList, http.MethodPost,
		`{"path":"/remote/nginx-ui/access/office.conf"}`)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "unsupported access list line")
	require.Empty(t, actions.accessListRequests)
}

func TestImportAccessListRejectsMissingInventoryAndRuntimeNode(t *testing.T) {
	t.Run("file outside inventory", func(t *testing.T) {
		source := newInventorySource("access_list", "office.conf", "/remote/nginx-ui/access/office.conf",
			resourceImportAccessListContent, false)
		actions := &fakeSiteImportActions{}
		useSiteImportSeams(t, actions, nil, source)

		recorder := serveSiteHandler(t, ImportAccessList, http.MethodPost,
			`{"path":"/remote/nginx-ui/access/missing.conf"}`)
		require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "file is not in the node inventory")
		require.Empty(t, source.readPaths)
		require.Empty(t, actions.accessListRequests)
	})

	t.Run("no runtime node", func(t *testing.T) {
		actions := &fakeSiteImportActions{}
		useSiteImportSeams(t, actions, nil, nil)

		recorder := serveSiteHandler(t, ImportAccessList, http.MethodPost,
			`{"path":"/remote/nginx-ui/access/office.conf"}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), "select a runtime node before importing")
		require.Empty(t, actions.accessListRequests)
	})
}
