package agentnode_test

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/internal/upstream/managed"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSiteBuildIndex is pure: it parses a site that lives on an agent node
// without touching the controller's filesystem or site index.
func TestSiteBuildIndex(t *testing.T) {
	content := []byte(`server {
    server_name example.com;
    listen 443 ssl;
    access_log /var/log/nginx/example.access.log;
    location / {
        proxy_pass http://backend_pool;
    }
}
`)
	index := site.BuildIndex("/srv/nginx/sites-available/example", content)
	require.NotNil(t, index)
	assert.Equal(t, "/srv/nginx/sites-available/example", index.Path)
	assert.Equal(t, string(content), index.Content)
	assert.Equal(t, []string{"https://example.com"}, index.Urls)
	require.NotEmpty(t, index.ProxyTargets)
	assert.NotEmpty(t, index.LogDirectives)

	// No content: no URLs, no crash, no index entry.
	empty := site.BuildIndex("/srv/nginx/sites-available/empty", nil)
	require.NotNil(t, empty)
	assert.Empty(t, empty.Urls)
}

func TestManagedFindReferencesIn(t *testing.T) {
	files := map[string]string{
		"/srv/nginx/sites-available/app":               "server {\n location / { proxy_pass http://backend_pool; }\n}\n",
		"/srv/nginx/sites-available/other":             "server {\n location / { proxy_pass http://another_pool; }\n}\n",
		"/srv/nginx/conf.d/upstream-backend_pool.conf": "upstream backend_pool {\n server 127.0.0.1:8080;\n}\n",
		"/srv/nginx/conf.d/extra.conf":                 "# proxy_pass http://backend_pool;\n",
	}
	refs := managed.FindReferencesIn(files, "backend_pool")
	require.Len(t, refs, 1, "commented directives and the upstream file itself are not references")
	assert.Equal(t, managed.ReferenceSite, refs[0].Type)
	assert.Equal(t, "app", refs[0].Name)
	assert.Equal(t, "/srv/nginx/sites-available/app", refs[0].Path)

	// A conf.d file referencing the group is a config reference.
	files["/srv/nginx/conf.d/router.conf"] = "map $http_host $x {\n default backend_pool;\n}\nserver { location / { proxy_pass http://backend_pool:8080; } }\n"
	refs = managed.FindReferencesIn(files, "backend_pool")
	require.Len(t, refs, 2)
	types := map[string]bool{refs[0].Type: true, refs[1].Type: true}
	assert.True(t, types[managed.ReferenceSite])
	assert.True(t, types[managed.ReferenceConfig])
}
