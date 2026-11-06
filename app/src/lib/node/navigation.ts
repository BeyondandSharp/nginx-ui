import type { Navigation } from '@/api/modules'
import modulesApi from '@/api/modules'
import { nodeScopeGeneration, onNodeScopeReset } from '@/lib/node/nodeScope'

function emptyNavigation(): Navigation {
  return {
    node_kind: 'full',
    features: {},
    menus: [],
    unsupported_pages: [],
  }
}

/**
 * Navigation and feature state of the selected node, resolved by the core.
 * The frontend keeps no copy of which pages a node can serve or which features
 * its modules enable.
 */
export const navigation = ref<Navigation>(emptyNavigation())

let loaded = false
let pending: Promise<void> | null = null

const featureRoutes: Record<string, string> = {
  dashboard: 'dashboard',
  nginx_log: 'nginx_log',
  terminal: 'terminal',
  dns: 'dns',
  certificates: 'certificates',
}

/** Maps a route path to the feature that gates it. */
export function featureForPath(path: string): string {
  if (path.startsWith('/system/self_check'))
    return 'selfcheck'
  const segment = path.replace(/^\//, '').split('/')[0]
  return featureRoutes[segment] ?? ''
}

export async function loadNavigation(force = false): Promise<void> {
  if (loaded && !force)
    return
  if (pending)
    return pending

  const generation = nodeScopeGeneration()
  pending = modulesApi.navigation()
    .then(response => {
      // A node switch may have happened while the request was in flight.
      if (generation !== nodeScopeGeneration())
        return
      navigation.value = response
      loaded = true
    })
    .catch(() => {
      if (generation !== nodeScopeGeneration())
        return
      // Stay unloaded: an unauthenticated request must retry after login.
      navigation.value = emptyNavigation()
    })
    .finally(() => {
      pending = null
    })
  return pending
}

export function refreshNavigation(): Promise<void> {
  loaded = false
  return loadNavigation(true)
}

onNodeScopeReset(() => {
  loaded = false
  pending = null
  navigation.value = emptyNavigation()
})

export function isModuleFeatureEnabled(feature: string): boolean {
  if (!feature)
    return true
  const value = navigation.value.features[feature]
  if (value === undefined)
    return true
  return value
}

/** Accepts both route-module paths ("sites") and URL paths ("/sites"). */
export function isRouteSupported(path: string): boolean {
  const first = path.replace(/^\//, '').split('/')[0]
  return !navigation.value.unsupported_pages.includes(first)
}
