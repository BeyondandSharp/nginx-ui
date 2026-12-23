import type { ListenDefaults } from '@/api/template'
import template from '@/api/template'
import { useSettingsStore } from '@/pinia'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import { isStandaloneAgent } from '@/views/site/siteCapabilities'
import { DEFAULT_LISTEN } from './listenParams'

/**
 * Loads the listen params of the current node. They are not cached, since the
 * settings or the selected node may change between two calls. When the
 * request fails the editor falls back to listening on all interfaces, as it
 * did before the setting existed.
 */
export async function getListenDefaults(): Promise<ListenDefaults> {
  const settingsStore = useSettingsStore()
  const capabilitiesStore = useNodeCapabilitiesStore()
  await capabilitiesStore.load(settingsStore.node.id)
  // A standalone agent does not serve the listen defaults endpoint; the listen
  // address settings live on the controller and are not pushed to it.
  if (isStandaloneAgent(capabilitiesStore.currentInfo))
    return DEFAULT_LISTEN

  try {
    const defaults = await template.get_listen()
    if (defaults?.http?.length && defaults?.https?.length)
      return defaults
  }
  catch (error) {
    console.error('Failed to load the listen defaults:', error)
  }
  return DEFAULT_LISTEN
}
