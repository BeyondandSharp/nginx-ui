// Package agentproto defines the wire contract between the Nginx UI controller
// and a standalone lightweight agent node.
//
// A standalone agent is a minimal binary that exposes only the primitives the
// controller needs to generate configuration and push it to the node. Both
// sides import this package (the controller directly, the agent as part of the
// same module) so the protocol version and capability names cannot drift.
//
// Capabilities are the primitives an agent reports in GET /api/agent/info.
// They are deliberately low level: the controller maps them to the UI
// capabilities it exposes, and the frontend only ever sees the UI mapping.
// See design/CONTRACT.md §2.3 and §3.3.
package agentproto

// Protocol is the wire protocol spoken by the standalone agent (cmd/agent).
// It is bumped whenever the payloads exchanged between the controller and the
// agent change. The legacy full-binary agent mode keeps its own protocol
// version and is unaffected by this constant.
const Protocol = 2

// Primitive capabilities advertised by a standalone agent. Each capability
// corresponds to the request namespace documented in CONTRACT.md §3.3.
const (
	// CapAnalytic covers the dashboard endpoints: GET /api/analytic/init,
	// WS /api/analytic and WS /api/analytic/nodes.
	CapAnalytic = "analytic"
	// CapNginx covers the nginx status and control endpoints, including
	// GET /api/nginx/status.
	CapNginx = "nginx"
	// CapConfig covers nginx configuration read/validation endpoints.
	CapConfig = "config"
	// CapSelfCheck covers the agent self-check endpoint.
	CapSelfCheck = "self_check"
	// CapSites covers site facts: GET /api/agent/sites.
	CapSites = "sites"
	// CapFiles covers file transactions: POST /api/agent/files/apply.
	// It is a write primitive used by sites and upstreams and is not mapped
	// to a UI capability of its own.
	CapFiles = "files"
	// CapRestore covers the whole-tree nginx configuration restore:
	// POST /api/agent/restore. It replaces the complete nginx configuration
	// directory and is used by the controller's "restore to node" flow.
	CapRestore = "restore"
	// CapProbe covers upstream socket probing: POST /api/agent/probe.
	CapProbe = "probe"
	// CapCertSync covers the certificate sync records:
	// GET/PUT/POST/DELETE /api/cert_sync*.
	CapCertSync = "cert_sync"
	// CapLogs covers the raw nginx log endpoints: /api/nginx_logs and
	// /api/nginx_log/*. Log indexing is intentionally not part of the
	// standalone agent, so there is no "logs_index" primitive here.
	CapLogs = "logs"
	// CapUpgrade covers the agent upgrade endpoints: /api/agent/upgrade*.
	// Upgrade lands in milestone M2.
	CapUpgrade = "upgrade"
)

// capabilities is the canonical, ordered list of primitive capabilities.
// Capabilities returns a copy of it so callers cannot mutate the contract.
var capabilities = []string{
	CapAnalytic,
	CapNginx,
	CapConfig,
	CapSelfCheck,
	CapSites,
	CapFiles,
	CapRestore,
	CapProbe,
	CapCertSync,
	CapLogs,
	CapUpgrade,
}

// Capabilities returns every primitive capability in a stable order. The
// returned slice is a fresh copy, so mutating it does not affect the contract
// or any other caller.
func Capabilities() []string {
	out := make([]string, len(capabilities))
	copy(out, capabilities)
	return out
}

// Supports reports whether name is present in caps. A nil or empty caps slice
// supports nothing. Callers should use it on the capabilities reported by an
// agent in GET /api/agent/info.
func Supports(caps []string, name string) bool {
	for _, c := range caps {
		if c == name {
			return true
		}
	}
	return false
}
