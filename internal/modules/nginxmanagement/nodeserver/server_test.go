package nodeserver

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/moduleapi"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// bootstrapFixtureServer builds the node handler engine on the fixture database.
func bootstrapFixtureServer(t *testing.T, fixture *nodeFixture) *Server {
	t.Helper()
	server, err := Bootstrap(fixture.storeConfig("7"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	return server
}

func TestServerServesNodeRecordRoutes(t *testing.T) {
	fixture := newNodeFixture(t)
	server := bootstrapFixtureServer(t, fixture)
	_, err := server.Store().Seed(context.Background(), decodeSeed(t, seedPayload()))
	require.NoError(t, err)

	cases := []struct {
		name     string
		method   string
		path     string
		query    string
		contains []string
	}{
		{name: "site list", method: http.MethodGet, path: "/api/sites", contains: []string{"example.com"}},
		{name: "site get", method: http.MethodGet, path: "/api/sites/example.com", contains: []string{"example.com"}},
		{name: "stream list", method: http.MethodGet, path: "/api/streams", contains: []string{"app.conf"}},
		{name: "access list", method: http.MethodGet, path: "/api/access_lists", contains: []string{"node-acl"}},
		{name: "upstream list", method: http.MethodGet, path: "/api/upstreams", contains: []string{"node"}},
		{name: "snippet list", method: http.MethodGet, path: "/api/snippets", contains: []string{"example.conf"}},
		{name: "config list", method: http.MethodGet, path: "/api/configs", contains: []string{"nginx.conf"}},
		{name: "config get", method: http.MethodGet, path: "/api/config", query: "path=nginx.conf", contains: []string{"events {}"}},
		{name: "templates", method: http.MethodGet, path: "/api/templates/configs", contains: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := server.Serve(context.Background(), moduleapi.Params{Method: tc.method, Path: tc.path, Query: tc.query})
			require.Equal(t, http.StatusOK, response.Status, "%s: %s", tc.path, string(response.Body))
			for _, want := range tc.contains {
				require.Contains(t, string(response.Body), want)
			}
		})
	}
}

func TestServerExcludesControllerSideRoutes(t *testing.T) {
	fixture := newNodeFixture(t)
	server := bootstrapFixtureServer(t, fixture)

	// The ingress reads, the certificate import, auto-cert enrollment and
	// HTTPS onboarding stay controller-side; the core-owned reads are not
	// mounted either.
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/ingresses"},
		{http.MethodGet, "/api/ingresses/example"},
		{http.MethodPost, "/api/certificate_import"},
		{http.MethodPost, "/api/auto_cert/example.com"},
		{http.MethodDelete, "/api/auto_cert/example.com"},
		{http.MethodPost, "/api/sites/example.com/https/check"},
		{http.MethodGet, "/api/site_navigation"},
		{http.MethodGet, "/api/site_navigation/status"},
		{http.MethodGet, "/api/upstream/availability"},
		{http.MethodGet, "/api/upstream/sockets"},
	}
	for _, tc := range cases {
		response := server.Serve(context.Background(), moduleapi.Params{Method: tc.method, Path: tc.path})
		require.Equal(t, http.StatusNotFound, response.Status, "%s %s: %s", tc.method, tc.path, string(response.Body))
	}
}

// TestServerRestoresNodeCallerForWrites proves the node engine rebuilds a
// caller for the handlers that read middleware.CurrentUser. The node has no
// users table, so the bootstrap supplies a synthetic caller carrying the
// forwarded id. The write also exercises the configuration deployment record
// and the edit history tables the node schema keeps for the handlers.
func TestServerRestoresNodeCallerForWrites(t *testing.T) {
	fixture := newNodeFixture(t)
	server := bootstrapFixtureServer(t, fixture)

	response := server.Serve(context.Background(), moduleapi.Params{
		Method: http.MethodPost,
		Path:   "/api/snippets",
		Body:   `{"file":"node-written.conf","content":"# written by the node module\n"}`,
		User:   5,
	})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.FileExists(t, filepath.Join(fixture.nginxDir, "snippets", "node-written.conf"))

	var configs int64
	require.NoError(t, server.Store().DB().Model(&model.Config{}).Count(&configs).Error)
	require.EqualValues(t, 1, configs)

	// The synthetic caller never reaches a users table: the node database has
	// none.
	var tables []struct{ Name string }
	require.NoError(t, server.Store().DB().Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'users'").Scan(&tables).Error)
	require.Empty(t, tables)
}

func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	fixture := newNodeFixture(t)
	server := bootstrapFixtureServer(t, fixture)
	response := server.Serve(context.Background(), moduleapi.Params{Method: http.MethodGet, Path: "/api/nginx-management-node/unknown"})
	require.Equal(t, http.StatusNotFound, response.Status)
}

// TestServerWorksWithoutControllerConfiguration proves the node bootstrap does
// not need app.ini: only the agent environment is mapped onto the settings.
func TestServerWorksWithoutControllerConfiguration(t *testing.T) {
	fixture := newNodeFixture(t)
	_, err := os.Stat(filepath.Join(fixture.base, "app.ini"))
	require.ErrorIs(t, err, os.ErrNotExist)

	server := bootstrapFixtureServer(t, fixture)
	response := server.Serve(context.Background(), moduleapi.Params{Method: http.MethodGet, Path: "/api/sites"})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
}
