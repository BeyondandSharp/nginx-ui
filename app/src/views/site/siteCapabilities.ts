import type { AgentInfo } from '@/api/agent'
import { supportsCapability } from '@/lib/node/capabilities'

// Feature gates of the site pages, derived from the selected node.
//
// A standalone lightweight agent (protocol 2 or later) has no node database,
// no site monitor, no ACME runtime and no plugins, and the controller does not
// serve the site HTTPS onboarding endpoints for it. The controller maps the
// agent's primitive capabilities onto UI capabilities (CONTRACT.md §2.3), so
// these gates only need the UI capabilities plus the protocol to tell a
// standalone agent from the legacy full-binary agent mode (protocol 1), which
// still serves every page itself.
//
// The helpers stay free of Vue and Pinia so the gating rules can be unit
// tested in isolation; components read the node info from the capabilities
// store and pass it in.

/**
 * Whether the node is a standalone lightweight agent.
 *
 * A full Nginx UI instance reports `agent_mode: false` and a legacy agent
 * reports protocol 1; both keep the original site experience. Unknown info
 * (not loaded yet, or the controller-local info request failed) is treated as
 * a full instance so a slow response never hides a working page.
 */
export function isStandaloneAgent(info?: AgentInfo | null): boolean {
  return info?.agent_mode === true && (info.agent_protocol ?? 0) >= 2
}

/** Maintenance mode parses the whole site on the node; an agent has no database. */
export function supportsSiteMaintenance(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'site_maintenance')
}

/** Namespaces and their batch edit exist only on instances with a database. */
export function supportsNamespaces(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'namespaces')
}

/** DNS record linking needs the node database and the node's DNS provider. */
export function supportsDNSRecords(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'dns')
}

/** The access control card edits the access list store of the node. */
export function supportsAccessControl(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'access_lists')
}

/** The structured log dashboard needs the controller-side log index. */
export function supportsLogIndex(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'logs_index')
}

/** The site log links need the node log endpoints (controller or agent). */
export function supportsSiteLogs(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'logs')
}

/**
 * The backend-orchestrated HTTPS onboarding (ACME challenge probes, config
 * rewrite and reload) runs on the selected node. A standalone agent does not
 * serve it in v1, so the wizard's SSL step and the site editor's HTTPS card are
 * hidden there; an existing certificate can still be picked from the site
 * editor. `acme` alone is not the gate: it is also advertised by a standalone
 * agent, whose certificate manager lives on the controller.
 */
export function supportsHTTPSOnboarding(info?: AgentInfo | null): boolean {
  return !isStandaloneAgent(info)
}
