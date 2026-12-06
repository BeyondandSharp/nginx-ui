import type { NodeSwitchBlocker, SupportedAgentProtocols, SwitchableNode } from '@/lib/node/switch'
import { getNodeSwitchBlocker } from '@/lib/node/switch'

export interface NodeScopeTab {
  id: number
  name: string
  isLocal: boolean
  isCurrent: boolean
  online: boolean
  /** Why the tab cannot be opened, or null when it can. */
  blocker: NodeSwitchBlocker | null
}

export interface BuildNodeScopeTabsOptions {
  /** Localized name of the local instance, usually the server name. */
  localName: string
  /** Enabled nodes, already ordered the way they should be shown. */
  nodes?: SwitchableNode[]
  currentId?: number
  localVersion?: string
  /** One accepted protocol or the list of protocols the controller supports. */
  supportedAgentProtocol?: SupportedAgentProtocols
}

/**
 * Turns the local instance and the enabled nodes into the tabs of the
 * settings page. The local instance always comes first and is never
 * blocked; remote tabs carry the same blocker as the node switcher.
 */
export function buildNodeScopeTabs(options: BuildNodeScopeTabsOptions): NodeScopeTab[] {
  const currentId = options.currentId ?? 0
  const tabs: NodeScopeTab[] = [
    {
      id: 0,
      name: options.localName,
      isLocal: true,
      isCurrent: currentId === 0,
      online: true,
      blocker: null,
    },
  ]

  for (const node of options.nodes ?? []) {
    if (!node.id)
      continue

    tabs.push({
      id: node.id,
      name: node.name ?? '',
      isLocal: false,
      isCurrent: node.id === currentId,
      online: !!node.status,
      blocker: getNodeSwitchBlocker(node, options.localVersion ?? '', options.supportedAgentProtocol),
    })
  }

  return tabs
}
