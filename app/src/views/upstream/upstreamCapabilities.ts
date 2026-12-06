import type { AgentInfo } from '@/api/agent'
import { supportsCapability } from '@/lib/node/capabilities'

// Feature gates of the upstream pages, derived from the selected node.

/**
 * Service discovery maps upstream servers from external providers, which only
 * local `upstream.discovery` plugins implement. A standalone agent runs no
 * plugins and its controller-side pages are local, so the region is hidden
 * there instead of requesting plugin endpoints the controller does not serve.
 */
export function supportsUpstreamDiscovery(info?: AgentInfo | null): boolean {
  return supportsCapability(info, 'plugins')
}
