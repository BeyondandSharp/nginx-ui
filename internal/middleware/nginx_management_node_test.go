package middleware

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNginxManagementNodeRoute(t *testing.T) {
	served := []string{
		"/api/sites",
		"/api/sites/:name",
		"/api/site_navigation/order",
		"/api/streams/:name",
		"/api/snippets",
		"/api/snippet_sync",
		"/api/snippet_preview",
		"/api/snippet_templates/:name",
		"/api/access_lists/:id",
		"/api/access_control/apply",
		"/api/configs",
		"/api/config",
		"/api/config_base_path",
		"/api/config_mkdir",
		"/api/config_sync_batch",
		"/api/config_histories",
		"/api/default_site_template",
		"/api/templates/block/:name",
		"/api/upstream/health_check/status",
		"/api/upstreams/:name",
	}
	for _, route := range served {
		require.True(t, NginxManagementNodeRoute(route), "%s must be served by the node module", route)
		require.True(t, nginxManagementNodePath(route), "%s must be part of the runtime proxy allowance", route)
	}

	stayedLocal := []string{
		"/api/sites/:name/https/check",
		"/api/auto_cert/:name",
		"/api/certificate_import",
		"/api/ingresses",
		"/api/ingresses/:name",
		"/api/site_inventory",
		"/api/site_import",
		"/api/node_inventory",
		"/api/snippet_import",
		"/api/access_list_import",
		"/api/stream_import",
		"/api/certs",
		"/api/site_navigation_ws",
	}
	for _, route := range stayedLocal {
		require.False(t, NginxManagementNodeRoute(route), "%s must stay controller-side", route)
	}
}

func TestRuntimeRouteAllowedDispatchedPrefixes(t *testing.T) {
	// The runtime node must be able to reach the wrapper for the dispatched
	// prefixes, including the ones that were not part of the pre-migration
	// runtime route list.
	for _, route := range []string{
		"/api/snippet_sync",
		"/api/snippet_preview",
		"/api/snippet_templates/:name",
		"/api/access_control/apply",
		"/api/default_site_template",
		"/api/templates/block/:name",
		"/api/upstreams/:name",
		"/api/sites/:name/https/check",
		// The site import reads its source from the selected runtime node's
		// inventory and writes through the local node module, so the runtime
		// request must reach the core handler instead of a capability refusal.
		"/api/site_inventory",
		"/api/site_import",
		// The node inventory reads the selected runtime node's agent inventory,
		// so the runtime request must reach the core handler instead of a
		// capability refusal. The route stays core-served like the site
		// inventory.
		"/api/node_inventory",
	} {
		require.True(t, runtimeRouteAllowed(route), "%s must reach the dispatch wrapper on a runtime node", route)
	}

	// The remaining resource imports and ingress prefixes keep the
	// pre-migration runtime refusal. /api/certificate_import is allowed by the
	// pre-existing /api/certificate prefix, but the dispatch wrapper still
	// excludes it and keeps it controller-side.
	for _, route := range []string{
		"/api/snippet_import",
		"/api/access_list_import",
		"/api/stream_import",
		"/api/ingresses",
	} {
		require.False(t, runtimeRouteAllowed(route), "%s must keep the runtime node refusal", route)
	}
	require.True(t, runtimeRouteAllowed("/api/certificate_import"))
}
