package main

import "net/http"

// registerAgentNodeRoutes mounts the primitives a controller uses to manage
// sites and upstreams on a standalone agent. The routes are authenticated with
// the node credential like every other agent endpoint.
//
// See design/sites-upstream.md §4.2–§4.4.
func (s *server) registerAgentNodeRoutes(mux *http.ServeMux) {
	s.nodeRoute(mux, "GET /api/agent/sites", s.handleAgentSites)
	s.nodeRoute(mux, "POST /api/agent/files/apply", s.handleFilesApply)
	s.nodeRoute(mux, "POST /api/agent/probe", s.handleProbe)
}
