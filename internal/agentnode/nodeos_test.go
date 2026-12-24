package agentnode

import (
	"context"
	"net/http"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newWindowsSiteTestNode(t *testing.T, agent *siteTestAgent) *model.Node {
	t.Helper()
	agent.setNodeOS("windows")
	return newSiteTestNode(t, agent)
}

func TestNodeOperatingSystemCache(t *testing.T) {
	agent := newSiteTestAgent(t)
	agent.setNodeOS("windows")
	node := newSiteTestNode(t, agent)

	assert.Equal(t, "windows", nodeOperatingSystem(context.Background(), node))
	assert.Equal(t, "windows", nodeOperatingSystem(context.Background(), node))
	assert.Equal(t, 1, agent.nodeFactsRequestCount(), "the reported OS must be cached")
}

func TestWindowsSitePaths(t *testing.T) {
	t.Run("enable links with the .conf suffix and clears both maintenance markers", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "disabled"})
		agent.addSite(siteTestAgentSite{
			Name:        "maint",
			Content:     "server {}\n",
			Status:      "maintenance",
			Kind:        "symlink",
			EnabledPath: "/etc/nginx/sites-enabled/maint_nginx_ui_maintenance.conf",
		})
		node := newWindowsSiteTestNode(t, agent)

		require.NoError(t, EnableSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 1)
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/app.conf", Target: "../sites-available/app"}, request.Ops[0])

		require.NoError(t, EnableSite(siteTestContext(), node, "maint"))
		request = agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 3)
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/maint_nginx_ui_maintenance.conf"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/maint_nginx_ui_maintenance"}, request.Ops[1])
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/maint.conf", Target: "../sites-available/maint"}, request.Ops[2])

		assert.Equal(t, 1, agent.nodeFactsRequestCount(), "a batch of operations must reuse the cached OS")
	})

	t.Run("disable removes the .conf links", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{
			Name:        "app",
			Content:     "server {}\n",
			Status:      "enabled",
			Kind:        "symlink",
			EnabledPath: "/etc/nginx/sites-enabled/app.conf",
		})
		agent.addSite(siteTestAgentSite{
			Name:        "maint",
			Content:     "server {}\n",
			Status:      "maintenance",
			Kind:        "symlink",
			EnabledPath: "/etc/nginx/sites-enabled/maint_nginx_ui_maintenance.conf",
		})
		node := newWindowsSiteTestNode(t, agent)

		require.NoError(t, DisableSite(siteTestContext(), node, "app"))
		request := agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 2)
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/app.conf"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/app"}, request.Ops[1])

		require.NoError(t, DisableSite(siteTestContext(), node, "maint"))
		request = agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 2)
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/maint_nginx_ui_maintenance.conf"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/maint_nginx_ui_maintenance"}, request.Ops[1])
	})

	t.Run("rename relinks with the .conf suffix", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		content := "server {\n    listen 80;\n}\n"
		agent.addSite(siteTestAgentSite{
			Name:        "old",
			Content:     content,
			Status:      "enabled",
			Kind:        "symlink",
			EnabledPath: "/etc/nginx/sites-enabled/old.conf",
		})
		node := newWindowsSiteTestNode(t, agent)

		require.NoError(t, RenameSite(siteTestContext(), node, "old", "new"))
		request := agent.lastApplyRequest(t)
		assert.Equal(t, "reload", request.Apply)
		require.Len(t, request.Ops, 4)
		assert.Equal(t, FileOp{Op: "rename", From: "sites-available/old", To: "sites-available/new", IfMatch: siteTestSHA256(content)}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/old.conf"}, request.Ops[1])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/old"}, request.Ops[2])
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/new.conf", Target: "../sites-available/new"}, request.Ops[3])
	})

	t.Run("batch enable and disable use .conf links", func(t *testing.T) {
		agent := newSiteTestAgent(t)
		agent.addSite(siteTestAgentSite{Name: "one", Content: "server {}\n", Status: "disabled"})
		agent.addSite(siteTestAgentSite{
			Name:        "two",
			Content:     "server {}\n",
			Status:      "maintenance",
			Kind:        "symlink",
			EnabledPath: "/etc/nginx/sites-enabled/two_nginx_ui_maintenance.conf",
		})
		agent.addSite(siteTestAgentSite{Name: "three", Content: "server {}\n", Status: "enabled", Kind: "symlink", EnabledPath: "/etc/nginx/sites-enabled/three.conf"})
		node := newWindowsSiteTestNode(t, agent)

		require.NoError(t, SetSitesEnabled(siteTestContext(), node, []string{"one", "two", "three"}, true))
		request := agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 4)
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/one.conf", Target: "../sites-available/one"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/two_nginx_ui_maintenance.conf"}, request.Ops[1])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/two_nginx_ui_maintenance"}, request.Ops[2])
		assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/two.conf", Target: "../sites-available/two"}, request.Ops[3])

		require.NoError(t, SetSitesEnabled(siteTestContext(), node, []string{"one", "three", "two"}, false))
		request = agent.lastApplyRequest(t)
		require.Len(t, request.Ops, 6)
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/one.conf"}, request.Ops[0])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/one"}, request.Ops[1])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/three.conf"}, request.Ops[2])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/three"}, request.Ops[3])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/two.conf"}, request.Ops[4])
		assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/two"}, request.Ops[5])

		assert.Equal(t, 1, agent.nodeFactsRequestCount(), "the batch must reuse the cached OS")
	})
}

func TestWindowsSiteStatusMapping(t *testing.T) {
	withSiteTestLogWhitelist(t, "/var/log/nginx", "/etc/nginx")
	agent := newSiteTestAgent(t)
	agent.addSite(siteTestAgentSite{
		Name:        "app",
		Content:     "server {\n    listen 80;\n}\n",
		Status:      "enabled",
		Kind:        "symlink",
		Target:      "../sites-available/app",
		EnabledPath: "/etc/nginx/sites-enabled/app.conf",
	})
	node := newWindowsSiteTestNode(t, agent)

	// The agent reports the site name and a .conf enabled path. The controller
	// keeps the site name and never turns the link name into the site name.
	response, err := ClientFor(node).Sites(context.Background(), "", true)
	require.NoError(t, err)
	require.Len(t, response.Data, 1)
	assert.Equal(t, "app", response.Data[0].Name)
	assert.Equal(t, "/etc/nginx/sites-enabled/app.conf", response.Data[0].EnabledPath)
	assert.Equal(t, "../sites-available/app", response.Data[0].EnabledTarget)
	assert.Equal(t, "enabled", response.Data[0].Status)

	detail, err := GetSite(context.Background(), node, "app")
	require.NoError(t, err)
	assert.Equal(t, "app", detail.Name)
	assert.Equal(t, site.StatusEnabled, detail.Status)

	// Disabling resolves the same name and removes the .conf link.
	require.NoError(t, DisableSite(siteTestContext(), node, "app"))
	request := agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 2)
	assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/app.conf"}, request.Ops[0])
	assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/app"}, request.Ops[1])

	// The status read back now says disabled, and enabling uses the .conf link.
	require.NoError(t, EnableSite(siteTestContext(), node, "app"))
	request = agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 1)
	assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/app.conf", Target: "../sites-available/app"}, request.Ops[0])
}

func TestLinuxSitePathsUnchanged(t *testing.T) {
	agent := newSiteTestAgent(t)
	content := "server {\n    listen 80;\n}\n"
	agent.addSite(siteTestAgentSite{Name: "app", Content: content, Status: "disabled"})
	agent.addSite(siteTestAgentSite{Name: "maint", Content: content, Status: "maintenance", Kind: "symlink"})
	agent.addSite(siteTestAgentSite{Name: "old", Content: content, Status: "enabled", Kind: "symlink"})
	agent.addSite(siteTestAgentSite{Name: "one", Content: content, Status: "disabled"})
	agent.addSite(siteTestAgentSite{Name: "maint2", Content: content, Status: "maintenance", Kind: "symlink"})
	node := newSiteTestNode(t, agent)

	require.NoError(t, EnableSite(siteTestContext(), node, "app"))
	request := agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 1)
	assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/app", Target: "../sites-available/app"}, request.Ops[0])

	require.NoError(t, EnableSite(siteTestContext(), node, "maint"))
	request = agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 2)
	assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/maint_nginx_ui_maintenance"}, request.Ops[0])
	assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/maint", Target: "../sites-available/maint"}, request.Ops[1])

	require.NoError(t, RenameSite(siteTestContext(), node, "old", "new"))
	request = agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 3)
	assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/old"}, request.Ops[1])
	assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/new", Target: "../sites-available/new"}, request.Ops[2])

	require.NoError(t, SetSitesEnabled(siteTestContext(), node, []string{"one"}, true))
	request = agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 1)
	assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/one", Target: "../sites-available/one"}, request.Ops[0])

	require.NoError(t, DisableSite(siteTestContext(), node, "one"))
	request = agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 1)
	assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/one"}, request.Ops[0])

	require.NoError(t, DisableSite(siteTestContext(), node, "maint2"))
	request = agent.lastApplyRequest(t)
	require.Len(t, request.Ops, 1)
	assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/maint2_nginx_ui_maintenance"}, request.Ops[0])

	assert.Equal(t, 1, agent.nodeFactsRequestCount())
}

func TestNodeOSLookupFailureFallsBack(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*siteTestAgent)
	}{
		{
			name:      "missing OS field",
			configure: func(agent *siteTestAgent) { agent.setNodeOS("") },
		},
		{
			name:      "node facts endpoint fails",
			configure: func(agent *siteTestAgent) { agent.setNodeFactsStatus(http.StatusInternalServerError) },
		},
		{
			name:      "legacy agent without the endpoint",
			configure: func(agent *siteTestAgent) { agent.setNodeFactsStatus(http.StatusNotFound) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := newSiteTestAgent(t)
			agent.setNodeOS("windows")
			tt.configure(agent)
			agent.addSite(siteTestAgentSite{Name: "app", Content: "server {}\n", Status: "disabled"})
			node := newSiteTestNode(t, agent)

			require.NoError(t, EnableSite(siteTestContext(), node, "app"))
			request := agent.lastApplyRequest(t)
			require.Len(t, request.Ops, 1)
			assert.Equal(t, FileOp{Op: "symlink", Path: "sites-enabled/app", Target: "../sites-available/app"}, request.Ops[0])

			// The failed lookup is remembered too, so a second operation does
			// not pay for it again.
			require.NoError(t, DisableSite(siteTestContext(), node, "app"))
			request = agent.lastApplyRequest(t)
			require.Len(t, request.Ops, 1)
			assert.Equal(t, FileOp{Op: "remove_link", Path: "sites-enabled/app"}, request.Ops[0])
			assert.Equal(t, 1, agent.nodeFactsRequestCount())
		})
	}
}
