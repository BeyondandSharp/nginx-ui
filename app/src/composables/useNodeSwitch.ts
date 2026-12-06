import { resetNodeScope } from '@/lib/node/nodeScope'
import { resolveSwitchLanding } from '@/lib/node/switch'
import { useSettingsStore } from '@/pinia'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'

/**
 * True while a switch is moving to its landing page. App.vue keeps the layout
 * unmounted meanwhile, so the page being left does not mount once more against
 * the new node (fetching from it, rewriting the URL) before the router moves on.
 */
export const isNodeSwitching = ref(false)

export interface NodeSwitchTarget {
  id: number
  name: string
}

export interface NodeSwitchOptions {
  /** Keeps the query string when the landing page is the current path. */
  keepQuery?: boolean
}

/** Resolves to false to cancel the pending switch. */
export type NodeSwitchGuard = () => boolean | Promise<boolean>

const guards = new Set<NodeSwitchGuard>()

/**
 * Registers a check that runs before a node switch, such as the unsaved
 * changes prompt. Returning false aborts the switch. Returns an unregister
 * function.
 */
export function registerNodeSwitchGuard(guard: NodeSwitchGuard): () => void {
  guards.add(guard)
  return () => {
    guards.delete(guard)
  }
}

async function confirmSwitch(): Promise<boolean> {
  for (const guard of guards) {
    try {
      if (!await guard())
        return false
    }
    catch (error) {
      // A broken guard must not leave the switch half started.
      console.error('Node switch guard failed:', error)
      return false
    }
  }
  return true
}

/**
 * Switches the node that every request is proxied to, without reloading the
 * page. App.vue keys the layout by node id, so everything under it remounts:
 * pages refetch and their sockets reconnect to the new node. State that
 * outlives the layout (stores, module caches) is dropped via resetNodeScope().
 */
export function useNodeSwitch() {
  const router = useRouter()
  const settingsStore = useSettingsStore()
  const capabilitiesStore = useNodeCapabilitiesStore()

  async function switchNode(target: NodeSwitchTarget, options: NodeSwitchOptions = {}) {
    if (target.id === settingsStore.node.id)
      return

    if (!await confirmSwitch())
      return

    isNodeSwitching.value = true
    try {
      // Read the target's info from this controller before the switch, so an
      // agent that cannot serve the current page lands on the dashboard
      // instead of opening a page it would answer with 404s.
      await capabilitiesStore.load(target.id, { force: true })

      settingsStore.node.id = target.id
      settingsStore.node.name = target.name

      resetNodeScope()

      // After the node change on purpose: hiddenInSidebar reads the new node.
      const current = router.currentRoute.value
      const required = current.meta.capabilities ?? []
      const supported = capabilitiesStore.supportsAll(required, target.id)
      const landing = supported
        ? resolveSwitchLanding(current)
        : '/dashboard'

      // Queries often carry the old node's ids (namespace filters, directories),
      // so land on the bare path unless the caller keeps them (?tab=).
      const destination = options.keepQuery && landing === current.path
        ? { path: landing, query: current.query }
        : landing

      if (router.resolve(destination).fullPath !== current.fullPath)
        await router.replace(destination)
    }
    finally {
      isNodeSwitching.value = false
    }
  }

  function switchToLocal() {
    return switchNode({ id: 0, name: 'Local' })
  }

  return {
    switchNode,
    switchToLocal,
  }
}
