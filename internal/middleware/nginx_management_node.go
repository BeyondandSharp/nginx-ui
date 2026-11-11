package middleware

import "strings"

// nginxManagementNodePrefixes are the registered controller prefixes whose
// nginx-management HTTP routes the node module serves for a runtime node. The
// list is the record/file surface: sites, streams, snippets, access lists and
// access control, the configuration browser and editor, templates, managed
// upstreams and the site navigation mutations.
var nginxManagementNodePrefixes = []string{
	"/api/sites",
	"/api/site_navigation",
	"/api/streams",
	"/api/snippets",
	"/api/snippet_sync",
	"/api/snippet_preview",
	"/api/snippet_templates",
	"/api/access_lists",
	"/api/access_control",
	"/api/config_base_path",
	"/api/configs",
	"/api/config",
	"/api/config_mkdir",
	"/api/config_rename",
	"/api/config_delete",
	"/api/config_sync_batch",
	"/api/config_sync_directory",
	"/api/config_histories",
	"/api/default_site_template",
	"/api/templates",
	"/api/upstream",
	"/api/upstreams",
}

// nginxManagementNodeExcludedRoutes stay on the controller even though their
// prefix is served by the node module. Certificate issuance and import routes
// talk to the controller certificate store and ACME account, and the HTTPS
// pre-flight check probes the controller-side onboarding state, so none of
// them can run inside the node module.
//
// The node inventory and import routes are also controller-side, but they are
// not covered by a prefix above: they read the selected runtime node through
// the agent inventory API, read the local full core through the node module's
// inventory.list action, and write controller records the node module must not
// own.
var nginxManagementNodeExcludedRoutes = map[string]struct{}{
	"/api/sites/:name/https/check": {},
	"/api/auto_cert/:name":         {},
	"/api/certificate_import":      {},
}

// nginxManagementNodePath reports whether path falls under a prefix the node
// module serves. It is the prefix-only check, so an excluded route under an
// otherwise served prefix still counts here; NginxManagementNodeRoute applies
// the route exclusions.
func nginxManagementNodePath(path string) bool {
	for _, prefix := range nginxManagementNodePrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// NginxManagementNodeRoute reports whether a registered nginx-management route
// is executed by the node module when the request targets a runtime node. A
// local full core keeps the controller artifact dispatch regardless of this
// answer.
func NginxManagementNodeRoute(fullPath string) bool {
	if _, excluded := nginxManagementNodeExcludedRoutes[fullPath]; excluded {
		return false
	}
	return nginxManagementNodePath(fullPath)
}
