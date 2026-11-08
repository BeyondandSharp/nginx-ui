package middleware

import "testing"

func TestRuntimeRouteAllowed(t *testing.T) {
	allowed := []string{
		"/api/sites",
		"/api/sites/example.com",
		"/api/nginx/test",
		"/api/nginx/status",
		"/api/config",
		"/api/certificates",
		"/api/snippets",
		"/api/access_lists",
		"/api/upstream/list",
		"/api/analytic/init",
		"/api/node",
		"/api/site_navigation",
		"/api/backup",
		"/api/auto_backup",
		"/api/auto_backup/1/run",
	}
	for _, route := range allowed {
		if !runtimeRouteAllowed(route) {
			t.Fatalf("route %q should be allowed", route)
		}
	}

	refused := []string{
		"/api/terminal",
		"/api/settings",
		"/api/users",
		"/api/restore",
		"/api/mcp",
		"/api/llm",
		"/api/license",
		"/api/upgrade/release",
		"/api/upgrade/current",
		"/api/upgrade/channel",
	}
	for _, route := range refused {
		if runtimeRouteAllowed(route) {
			t.Fatalf("route %q should be refused", route)
		}
	}
}

func TestRuntimeWebSocketAllowed(t *testing.T) {
	if runtimeWebSocketAllowed("/api/analytic/intro") {
		t.Fatal("runtime analytics intro WebSocket must keep the pre-migration refusal")
	}
	if !runtimeWebSocketAllowed("/api/nginx_log") {
		t.Fatal("runtime log WebSocket should be served by the bridge")
	}
	if !runtimeWebSocketAllowed("/api/site_navigation_ws") {
		t.Fatal("runtime site navigation WebSocket should be served by the bridge")
	}
	if !runtimeWebSocketAllowed("/api/analytic") {
		t.Fatal("runtime analytic WebSocket should be served by the bridge")
	}
	if !runtimeWebSocketAllowed("/api/nginx/detail_status/ws") {
		t.Fatal("runtime nginx detail WebSocket should be served by the module bridge")
	}
	if !runtimeWebSocketAllowed("/api/domain/example.com/cert") {
		t.Fatal("runtime certificate issuance WebSocket should reach the ACME bridge")
	}
	if !runtimeWebSocketAllowed("/api/certs/1/revoke") {
		t.Fatal("runtime certificate revoke WebSocket should reach the certificate bridge")
	}
	if !runtimeRouteAllowed("/api/dns/challenge/check") {
		t.Fatal("runtime DNS challenge API should be allowed")
	}
	if !runtimeRouteAllowed("/api/acme_users") {
		t.Fatal("runtime ACME user API should be allowed")
	}
}
