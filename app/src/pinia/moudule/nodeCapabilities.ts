import type { AgentInfo } from '@/api/agent'
import agentApi from '@/api/agent'
import { supportsCapabilities, supportsCapability } from '@/lib/node/capabilities'
import { useSettingsStore } from './settings'

// How long a failed info request is trusted before it is retried. The
// endpoint is controller-local, so a failure usually means the backend is
// older than this frontend; talking to it on every navigation is pointless.
const RETRY_AFTER_MS = 30_000

export const useNodeCapabilitiesStore = defineStore('nodeCapabilities', () => {
  const settingsStore = useSettingsStore()

  // Agent info by node id; 0 is the local instance.
  const infos = ref<Record<number, AgentInfo>>({})
  const failedAt = ref<Record<number, number>>({})
  const pending = new Map<number, Promise<AgentInfo | undefined>>()

  const currentInfo = computed<AgentInfo | undefined>(() => infos.value[settingsStore.node.id])
  /** Whether the selected node is a lightweight agent rather than a full UI. */
  const isAgent = computed(() => currentInfo.value?.agent_mode === true)

  function getInfo(nodeId: number): AgentInfo | undefined {
    return infos.value[nodeId || 0]
  }

  async function fetchInfo(nodeId: number): Promise<AgentInfo | undefined> {
    const request = agentApi.getAgentInfo(nodeId === 0
      ? undefined
      : nodeId)
      .then(info => {
        infos.value[nodeId] = info
        delete failedAt.value[nodeId]
        return info
      })
      .catch(error => {
        // Unknown capabilities are treated as unrestricted, so an older
        // backend keeps working instead of hiding every page.
        console.error('Failed to load agent info:', error)
        failedAt.value[nodeId] = Date.now()
        return undefined
      })
      .finally(() => {
        pending.delete(nodeId)
      })

    pending.set(nodeId, request)
    return request
  }

  /** Caches the info of one node; `force` bypasses the failure backoff. */
  async function load(nodeId = 0, options: { force?: boolean } = {}): Promise<AgentInfo | undefined> {
    const id = nodeId || 0
    const cached = infos.value[id]
    if (cached && !options.force)
      return cached

    const inflight = pending.get(id)
    if (inflight)
      return inflight

    const failed = failedAt.value[id]
    if (!options.force && failed !== undefined && Date.now() - failed < RETRY_AFTER_MS)
      return undefined

    return fetchInfo(id)
  }

  /**
   * Whether `nodeId` (default: the selected node) supports `capability`.
   * Unknown info and full Nginx UI instances support everything.
   */
  function supports(capability: string, nodeId = settingsStore.node.id): boolean {
    return supportsCapability(infos.value[nodeId || 0], capability)
  }

  /** Convenience wrapper for a route that needs several capabilities. */
  function supportsAll(capabilities: readonly string[], nodeId = settingsStore.node.id): boolean {
    return supportsCapabilities(infos.value[nodeId || 0], capabilities)
  }

  return {
    infos: readonly(infos),
    currentInfo,
    isAgent,
    getInfo,
    load,
    supports,
    supportsAll,
  }
})
