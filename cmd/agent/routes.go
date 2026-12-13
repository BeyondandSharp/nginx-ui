package main

import (
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentproto"
)

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealthz)

	s.nodeRoute(mux, "GET /api/agent/info", s.handleAgentInfo)
	s.nodeRoute(mux, "GET /api/node", s.handleNodeInfo)
	s.nodeRoute(mux, "POST /api/node/pair/upgrade", s.handlePairUpgrade)
	s.nodeRoute(mux, "POST /api/node/credentials/{credential_id}/rotation", s.handleRotationBegin)
	s.nodeRoute(mux, "POST /api/node/credentials/{credential_id}/rotation/confirm", s.handleRotationConfirm)

	s.nodeRoute(mux, "GET /api/analytic/intro", s.handleAnalyticIntro)
	s.nodeRoute(mux, "GET /api/analytic/init", s.handleAnalyticInit)
	s.nodeRoute(mux, "GET /api/analytic", s.handleAnalyticStream)
	s.nodeRoute(mux, "GET /api/analytic/nodes", s.handleAnalyticNodes)

	s.nodeRoute(mux, "GET /api/self_check", s.handleSelfCheck)
	s.nodeRoute(mux, "POST /api/self_check/{name}/fix", s.handleSelfCheckFix)
	s.nodeRoute(mux, "GET /api/self_check/timeout", s.handleSelfCheckTimeout)
	s.nodeRoute(mux, "GET /api/self_check/websocket", s.handleSelfCheckWebSocket)

	s.nodeRoute(mux, "GET /api/nginx/status", s.handleNginxStatus)
	s.nodeRoute(mux, "POST /api/nginx/test", s.handleNginxTest)
	s.nodeRoute(mux, "POST /api/nginx/reload", s.handleNginxReload)
	s.nodeRoute(mux, "POST /api/nginx/restart", s.handleNginxRestart)

	// The restore endpoint replaces the whole nginx configuration tree, so it
	// is mounted next to the nginx control endpoints behind node
	// authentication (CONTRACT.md §3.4).
	s.nodeRoute(mux, "POST /api/agent/restore", s.handleRestore)

	s.nodeRoute(mux, "GET /api/config_base_path", s.handleConfigBasePath)
	s.nodeRoute(mux, "GET /api/configs", s.handleConfigList)
	s.nodeRoute(mux, "POST /api/configs", s.handleConfigAdd)
	s.nodeRoute(mux, "GET /api/config", s.handleConfigGet)
	s.nodeRoute(mux, "POST /api/config", s.handleConfigEdit)
	s.nodeRoute(mux, "POST /api/config_mkdir", s.handleConfigMkdir)
	s.nodeRoute(mux, "POST /api/config_rename", s.handleConfigRename)
	s.nodeRoute(mux, "POST /api/config_delete", s.handleConfigDelete)
	s.nodeRoute(mux, "GET /api/config_histories", s.handleConfigHistories)
	s.nodeRoute(mux, "POST /api/config_sync_batch", s.handleConfigSyncBatch)
	s.nodeRoute(mux, "GET /api/config_sync_batch/{id}", s.handleConfigSyncBatchTask)

	// GET /api/upgrade/current is proxied by the controller after an upgrade to
	// verify the version and the new boot identifier (CONTRACT.md §8).
	s.nodeRoute(mux, "GET /api/upgrade/current", s.handleUpgradeCurrent)

	s.nodeRoute(mux, "PUT /api/cert_sync", s.handleCertSync)
	s.nodeRoute(mux, "GET /api/cert_sync", s.handleCertSyncList)
	s.nodeRoute(mux, "POST /api/cert_sync/paths", s.handleCertSyncPaths)
	s.nodeRoute(mux, "DELETE /api/cert_sync", s.handleCertSyncRemove)

	// Registrars split the route table so parallel workflows can fill their
	// own file without touching this one (CONTRACT.md §3.1).
	s.registerAgentNodeRoutes(mux)
	s.registerLogRoutes(mux)
	s.registerUpgradeRoutes(mux)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	})
	return mux
}

// nodeRoute registers a handler behind node authentication.
func (s *server) nodeRoute(mux *http.ServeMux, pattern string, handler http.HandlerFunc) {
	mux.Handle(pattern, s.auth.requireNode(handler))
}

func (s *server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"version":     agentVersion(),
		"instance_id": s.instanceIDValue(),
	})
}

// handleUpgradeCurrent mirrors the full binary's version endpoint. The boot
// identifier changes on every start, which the controller uses to detect that
// the agent really restarted.
func (s *server) handleUpgradeCurrent(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":     agentVersion(),
		"build_id":    0,
		"total_build": 0,
		"short_hash":  agentShortHash(),
		"instance_id": s.instanceIDValue(),
	})
}

func (s *server) handleAgentInfo(w http.ResponseWriter, r *http.Request) {
	defaults := s.logDefaults()
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_mode":     true,
		"agent_protocol": agentproto.Protocol,
		"version":        agentVersion(),
		"capabilities":   agentproto.Capabilities(),
		"conf_dir":       s.nginx.confDir(),
		"log_defaults":   defaults,
	})
}

// handleNodeInfo mirrors the node information the full binary returns, so the
// controller can read the agent with the same code path.
func (s *server) handleNodeInfo(w http.ResponseWriter, r *http.Request) {
	memory := readMemoryStat()
	disk := readDiskStat(s.nginx.confDir())
	writeJSON(w, http.StatusOK, map[string]any{
		"node_runtime_info": map[string]any{
			"os":        runtime.GOOS,
			"arch":      runtime.GOARCH,
			"ex_path":   executablePath(),
			"in_docker": inDocker(),
			"cur_version": map[string]any{
				"version":     agentVersion(),
				"build_id":    0,
				"total_build": 0,
				"short_hash":  "",
			},
		},
		"version":        agentVersion(),
		"cpu_num":        cpuCount(),
		"memory_total":   memory.Total,
		"disk_total":     disk.Total,
		"agent_mode":     true,
		"agent_protocol": agentproto.Protocol,
	})
}

func inDocker() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return false
}

func uptimeSeconds() uint64 {
	stat := readUptime()
	return stat
}

var _ = time.Now

func queryValue(r *http.Request, key string) string {
	return r.URL.Query().Get(key)
}

func queryDefault(r *http.Request, key, fallback string) string {
	if value := r.URL.Query().Get(key); value != "" {
		return value
	}
	return fallback
}
