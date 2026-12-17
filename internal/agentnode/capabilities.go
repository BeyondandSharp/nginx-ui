package agentnode

import "github.com/0xJacky/Nginx-UI/internal/agentproto"

// UI capability names are what the controller reports to the frontend. They are
// a different vocabulary from the agent primitives in agentproto: a primitive
// only becomes a UI capability when the controller implements the page.
//
// AllUICapabilities must stay identical to AGENT_CAPABILITIES in
// app/src/api/agent.ts; capabilities_test.go reads the TypeScript file and
// fails on any drift.
const (
	UICapAnalytic  = "analytic"
	UICapNginx     = "nginx"
	UICapConfig    = "config"
	UICapSites     = "sites"
	UICapStreams   = "streams"
	UICapSnippets  = "snippets"
	UICapUpstream  = "upstream"
	UICapSettings  = "settings"
	UICapSelfCheck = "self_check"
	UICapAcme      = "acme"
	UICapDNS       = "dns"
	UICapSecurity  = "security"
	UICapLogs      = "logs"
	UICapTerminal  = "terminal"
	UICapIngress   = "ingress"
	UICapBackup    = "backup"
	// UICapRestore marks a node whose agent serves the restore primitive, so
	// the backup page may offer it as a restore-to-node target. Agents older
	// than the restore endpoint do not report it.
	UICapRestore   = "restore"
	UICapPlugins   = "plugins"
	UICapAccess    = "access_lists"
	UICapNamespace = "namespaces"
	UICapUpgrade   = "upgrade"
	// UICapLogsIndex marks nodes whose logs support the controller-side index
	// and structured search. It is reported by full instances and by the
	// legacy full-binary agent mode, never by a standalone agent.
	UICapLogsIndex = "logs_index"
	// The capabilities below are only served by a full instance and by the
	// legacy full-binary agent mode. A standalone agent has no node database
	// (site maintenance), no site monitor (navigation and health checks) and
	// no stub_status collectors (nginx performance), so UICapabilities never
	// maps them.
	UICapSiteNavigation   = "site_navigation"
	UICapSiteMaintenance  = "site_maintenance"
	UICapNginxPerformance = "nginx_performance"
)

// allUICapabilities is the canonical ordered list of UI capabilities. The order
// mirrors app/src/api/agent.ts so a diff is easy to read.
var allUICapabilities = []string{
	UICapAnalytic,
	UICapNginx,
	UICapConfig,
	UICapSites,
	UICapStreams,
	UICapSnippets,
	UICapUpstream,
	UICapSettings,
	UICapSelfCheck,
	UICapAcme,
	UICapDNS,
	UICapSecurity,
	UICapLogs,
	UICapTerminal,
	UICapIngress,
	UICapBackup,
	UICapRestore,
	UICapPlugins,
	UICapAccess,
	UICapNamespace,
	UICapUpgrade,
	UICapLogsIndex,
	UICapSiteNavigation,
	UICapSiteMaintenance,
	UICapNginxPerformance,
}

// AllUICapabilities returns every UI capability in a stable order. The returned
// slice is a copy.
func AllUICapabilities() []string {
	out := make([]string, len(allUICapabilities))
	copy(out, allUICapabilities)
	return out
}

// SupportedProtocols returns the agent protocol versions this controller
// accepts from a node. Protocol 1 is the legacy full-binary agent mode, which
// keeps being proxied; protocol 2 is the standalone agent that uses dispatch.
func SupportedProtocols() []int {
	return []int{1, agentproto.Protocol}
}

// IsStandaloneAgent reports whether the node runs the standalone lightweight
// agent. It is the only condition that enables dispatch: a full instance
// (agent_mode=false) and a legacy agent (protocol 1) keep being proxied.
func IsStandaloneAgent(info *Info) bool {
	return info != nil && info.AgentMode && info.AgentProtocol >= agentproto.Protocol
}

// UICapabilities maps the primitive capabilities an agent reports to the UI
// capabilities the controller can actually serve for it. A primitive is only
// mapped when the controller supports the feature, which is why the mapping
// lives here and not on the agent.
//
// sites needs the site facts and the file write primitive; upstream needs the
// probe primitive in addition to the file write primitive; files itself is not
// a UI capability. logs_index is never mapped: a standalone agent has no log
// index. The upgrade primitive is mapped since M2, when the controller-side
// upgrade endpoints and the agent upgrade primitives both exist.
func UICapabilities(info *Info) []string {
	if info == nil {
		return nil
	}
	mapped := make(map[string]bool, len(info.Capabilities))
	add := func(capability string) { mapped[capability] = true }

	has := func(name string) bool { return agentproto.Supports(info.Capabilities, name) }

	if has(agentproto.CapAnalytic) {
		add(UICapAnalytic)
	}
	if has(agentproto.CapNginx) {
		add(UICapNginx)
	}
	if has(agentproto.CapConfig) {
		add(UICapConfig)
	}
	if has(agentproto.CapSelfCheck) {
		add(UICapSelfCheck)
	}
	if has(agentproto.CapFiles) && has(agentproto.CapSites) {
		add(UICapSites)
	}
	if has(agentproto.CapFiles) && has(agentproto.CapProbe) {
		add(UICapUpstream)
	}
	if has(agentproto.CapCertSync) {
		add(UICapAcme)
	}
	if has(agentproto.CapLogs) {
		add(UICapLogs)
	}
	// The upgrade page is served by the controller itself (it pushes a binary
	// from the local release directory) and needs the agent upgrade
	// primitives, so the page is exposed exactly when the agent reports them.
	if has(agentproto.CapUpgrade) {
		add(UICapUpgrade)
	}
	// The restore page is served by the controller itself and pushes a whole
	// nginx tree to the node, so the node is a valid target exactly when its
	// agent reports the restore primitive.
	if has(agentproto.CapRestore) {
		add(UICapRestore)
	}

	out := make([]string, 0, len(mapped))
	for _, capability := range allUICapabilities {
		if mapped[capability] {
			out = append(out, capability)
		}
	}
	return out
}
