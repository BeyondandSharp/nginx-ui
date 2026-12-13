import { http } from '@uozi-admin/request'

/**
 * Wire protocols this controller accepts from a node. Protocol 1 is the
 * legacy full-binary agent mode; protocol 2 is the standalone lightweight
 * agent. Keep both while nodes are being migrated.
 */
export const SUPPORTED_AGENT_PROTOCOLS = [1, 2] as const

/** A protocol id from `SUPPORTED_AGENT_PROTOCOLS`. */
export type SupportedAgentProtocol = (typeof SUPPORTED_AGENT_PROTOCOLS)[number]

/**
 * Capabilities an agent may advertise. `null` in an info response means the
 * instance is a full Nginx UI and therefore supports all of them.
 */
export const AGENT_CAPABILITIES = [
  'analytic',
  'nginx',
  'config',
  'sites',
  'streams',
  'snippets',
  'upstream',
  'settings',
  'self_check',
  // Node-side features the controller can manage on an agent.
  'acme',
  'dns',
  'security',
  'logs',
  'terminal',
  'ingress',
  'backup',
  'restore',
  'plugins',
  'access_lists',
  'namespaces',
  'upgrade',
  // Log indexing is a UI capability of a full Nginx UI; the controller may
  // report it in addition to the primitives of a standalone agent.
  'logs_index',
  // UI capabilities the controller only exposes for a full instance: the
  // standalone agent has no node database (site maintenance), no site monitor
  // (navigation/health checks) and no stub_status collectors (nginx
  // performance). They are advertised by legacy agents, which do serve them.
  'site_navigation',
  'site_maintenance',
  'nginx_performance',
] as const

export type AgentCapability = (typeof AGENT_CAPABILITIES)[number]

export interface AgentInfo {
  /** True when the node runs in agent mode instead of a full Nginx UI. */
  agent_mode: boolean
  /** Wire protocol the agent speaks; compare with SUPPORTED_AGENT_PROTOCOLS. */
  agent_protocol: number
  version: string
  /** Capabilities the agent advertises; `null` means every capability. */
  capabilities: string[] | null
}

/**
 * Reads the agent info of `nodeId` from this controller. The request never
 * reaches the selected node: the controller queries the node itself.
 * Omitting `nodeId` (or passing 0) describes the local instance.
 */
function getAgentInfo(nodeId?: number): Promise<AgentInfo> {
  return http.get<AgentInfo>('/agent/info', {
    params: nodeId
      ? { node_id: nodeId }
      : {},
    skipNodeProxy: true,
  })
}

const agentApi = {
  getAgentInfo,
}

export default agentApi
