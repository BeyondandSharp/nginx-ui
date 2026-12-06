package main

import "net/http"

// registerUpgradeRoutes mounts the agent upgrade endpoints. Every endpoint is
// authenticated with the node credential; a paired Ed25519 identity is required
// unless [node] AllowLegacyUpgrade is enabled for development.
//
// See design/certs-logs-upgrade.md §4.3.
func (s *server) registerUpgradeRoutes(mux *http.ServeMux) {
	s.nodeRoute(mux, "GET /api/agent/upgrade", s.handleUpgradePreflight)
	s.nodeRoute(mux, "PUT /api/agent/upgrade", s.handleUpgradePush)
	s.nodeRoute(mux, "POST /api/agent/upgrade/confirm", s.handleUpgradeConfirm)
	s.nodeRoute(mux, "POST /api/agent/upgrade/rollback", s.handleUpgradeRollback)
}
