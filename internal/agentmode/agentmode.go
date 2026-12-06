// Package agentmode records whether this process runs as a lightweight
// agent that serves the node-side nginx control APIs, and what those APIs
// are.
package agentmode

import "sync/atomic"

// Protocol is the agent API protocol version. A controller compares it
// with its own Protocol before relying on the agent response.
const Protocol = 1

var enabled atomic.Bool

// Enable switches this process into agent mode. It must be called before
// the kernel and router start.
func Enable() {
	enabled.Store(true)
}

// Disable restores controller mode. It exists for tests that share a
// process with controller-mode behavior.
func Disable() {
	enabled.Store(false)
}

// Enabled reports whether this process runs as an agent.
func Enabled() bool {
	return enabled.Load()
}

// capabilities lists the node-side APIs an agent serves. The order is stable
// so callers can compare responses across versions. Controller-only features
// (login, users, installation, Host SSH, LLM, MCP, licenses, notifications)
// are deliberately absent.
var capabilities = []string{
	"analytic",
	"nginx",
	"config",
	"sites",
	"streams",
	"snippets",
	"upstream",
	"settings",
	"self_check",
	"acme",
	"dns",
	"security",
	"logs",
	"terminal",
	"ingress",
	"backup",
	"plugins",
	"access_lists",
	"namespaces",
	"upgrade",
	// The legacy full-binary agent mode keeps its own log indexer, site monitor
	// and nginx performance collectors, so it must keep advertising the UI
	// capabilities that gate those pages now that standalone agents hide them.
	"logs_index",
	"site_navigation",
	"site_maintenance",
	"nginx_performance",
}

// Capabilities returns a copy of the agent capability list.
func Capabilities() []string {
	return append([]string(nil), capabilities...)
}
