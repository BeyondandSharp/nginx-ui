package main

import "net/http"

// registerLogRoutes mounts the read-only nginx log endpoints the controller
// frontend calls by their original paths. Only Raw views are supported: there
// is no index, search or analytics endpoint on an agent.
//
// The agent-logs workflow fills this in Stage 2 (CONTRACT.md §3.3).
func (s *server) registerLogRoutes(mux *http.ServeMux) {
	s.nodeRoute(mux, "GET /api/nginx_logs", s.handleNginxLogList)
	s.nodeRoute(mux, "POST /api/nginx_log/page", s.handleNginxLogPage)
	s.nodeRoute(mux, "GET /api/nginx_log/default_log_dir", s.handleDefaultLogDir)
	s.nodeRoute(mux, "GET /api/nginx_log", s.handleNginxLogWebSocket)
	s.nodeRoute(mux, "GET /api/nginx_log/settings/advanced_indexing/status", s.handleAdvancedIndexingStatus)
}
