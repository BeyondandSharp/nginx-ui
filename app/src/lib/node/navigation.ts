import type { Navigation, NavigationPage } from '@/api/modules'
import modulesApi from '@/api/modules'
import { nodeScopeGeneration, onNodeScopeReset } from '@/lib/node/nodeScope'

function emptyNavigation(): Navigation {
  return {
    node_kind: 'full',
    features: {},
    menus: [],
    pages: [],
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

/**
 * Returns the module page that owns a route, preferring the longest prefix so
 * a sub-page can belong to a different module than its parent.
 */
export function pageForPath(path: string): NavigationPage | undefined {
  let match: NavigationPage | undefined
  for (const page of navigation.value.pages) {
    const prefix = page.path.replace(/\/$/, '')
    if (path !== prefix && !path.startsWith(`${prefix}/`))
      continue
    if (!match || prefix.length > match.path.length)
      match = page
  }
  return match
}

/** Reports whether a page is served by an installed and enabled module. */
export function isPageEnabled(path: string): boolean {
  const page = pageForPath(path)
  return !page || page.enabled
}

/** Returns the capabilities the current page needs but no provider offers. */
export function missingCapabilitiesForPath(path: string): string[] {
  return pageForPath(path)?.missing_capabilities ?? []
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
