package middleware

import (
	"strings"
)

// runtimeRouteAllowed reports whether a controller route can be served for a
// runtime node. The controller renders the metadata pages locally and uses the
// agent only for runtime facts; routes that assume the complete Nginx UI API
// are rejected with a capability error instead of proxying.
var runtimeRoutePrefixes = []string{
	"/api/nginx",
	"/api/nginx_log",
	"/api/analytic",
	"/api/node",
	"/api/sites",
	"/api/streams",
	"/api/config",
	"/api/certificate",
	"/api/certs",
	"/api/snippets",
	"/api/access_lists",
	"/api/upstream",
	"/api/namespaces",
	"/api/site_navigation",
	"/api/site_import",
	"/api/site_inventory",
	// The node inventory reads the selected runtime node's agent inventory, so
	// a runtime request must reach the core handler instead of a capability
	// refusal; the local full core answers through the node module.
	"/api/node_inventory",
	"/api/pty",
	"/api/domain",
	"/api/self_check",
	"/api/notifications",
	"/api/modules",
	"/api/module-api",
	"/api/plugins",
	"/api/dns",
	"/api/dns_credentials",
	"/api/acme_users",
	// The backup archive and auto-backup API are core services served by the
	// controller for a runtime node: a minimal agent cannot host the backup
	// controller artifact, and the routes were controller-local before the
	// migration.
	"/api/backup",
	"/api/auto_backup",
}

// runtimeWebSocketRoutes are the WebSocket feeds the controller is able to
// serve from local state plus agent polling.
var runtimeWebSocketRoutes = map[string]bool{
	// The intro feed is a full-node probe that streams controller-local
	// data, so a runtime node keeps the pre-migration 409 instead of being
	// shown the controller's own stats as if they were the node's.
	"/api/analytic/intro":           false,
	"/api/analytic":                 true,
	"/api/nginx/detail_status/ws":   true,
	"/api/nginx_log":                true,
	"/api/site_navigation_ws":       true,
	"/api/cluster/nodes/enabled":    false,
	"/api/upstream/availability_ws": true,
	"/api/pty":                      true,
	"/api/self_check/websocket":     true,
	"/api/analytic/nodes":           true,
}

func runtimeRouteAllowed(route string) bool {
	for _, prefix := range runtimeRoutePrefixes {
		if strings.HasPrefix(route, prefix) {
			return true
		}
	}
	// The nginx-management HTTP record/file surface is served by the node
	// module dispatch for a runtime node, so the proxy must let a dispatched
	// request reach the wrapper that makes the decision. The certificate
	// issuance, import and inventory routes stay controller-side and are not
	// part of the dispatched prefix list.
	return nginxManagementNodePath(route)
}

func runtimeWebSocketAllowed(route string) bool {
	if strings.HasPrefix(route, "/api/domain/") && strings.HasSuffix(route, "/cert") {
		return true
	}
	if strings.HasPrefix(route, "/api/certs/") && strings.HasSuffix(route, "/revoke") {
		return true
	}
	allowed, ok := runtimeWebSocketRoutes[route]
	return ok && allowed
}
