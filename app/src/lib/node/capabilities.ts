import type { AgentInfo } from '@/api/agent'

/**
 * Whether a node info response permits `capability`.
 *
 * Unknown info (not loaded yet, or the controller-local info request failed)
 * and full Nginx UI instances (`capabilities: null`) allow everything: an
 * older backend or a temporary failure must not hide pages. An agent allows
 * only the capabilities it advertises.
 *
 * Kept free of store state so the gating rules can be tested without Pinia.
 */
export function supportsCapability(info: AgentInfo | undefined | null, capability: string): boolean {
  if (!info || info.agent_mode !== true)
    return true

  if (!info.capabilities)
    return true

  return info.capabilities.includes(capability)
}

/** True when the node advertises every capability in `capabilities`. */
export function supportsCapabilities(
  info: AgentInfo | undefined | null,
  capabilities: readonly string[],
): boolean {
  return capabilities.every(capability => supportsCapability(info, capability))
}
