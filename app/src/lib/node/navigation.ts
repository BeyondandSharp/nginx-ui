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

/**
 * Returns the page owning a route when its module is not installed or enabled.
 * A route no module owns stays reachable, so the redirect only blocks known
 * pages.
 */
export function blockedPageForPath(path: string): NavigationPage | undefined {
  const page = pageForPath(path)
  if (!page || page.enabled)
    return undefined
  return page
}

/** A blocked navigation the shell reports until the user dismisses it. */
export interface UnavailablePageNotice {
  /** The requested route, kept so a module change can resolve the notice. */
  path: string
  /** The localized page title, falling back to the path. */
  title: string
  /** The module that owns the page and must be installed and enabled. */
  module: string
}

/**
 * The page the last navigation had to block. The route guard keeps redirecting
 * to the safe home page, but the shell surfaces this so the user learns which
 * module restores the page instead of being silently dropped.
 */
export const unavailablePageNotice = ref<UnavailablePageNotice | null>(null)

/**
 * Records the page blocked by navigation. A reachable page clears a stale
 * notice rather than leaving it pointing at a page that works again.
 */
export function noteUnavailablePage(path: string, title?: string): boolean {
  const page = blockedPageForPath(path)
  if (!page) {
    unavailablePageNotice.value = null
    return false
  }
  unavailablePageNotice.value = {
    path,
    title: title || path,
    module: page.module,
  }
  return true
}

/** Hides the notice until another navigation is blocked. */
export function dismissUnavailablePage(): void {
  unavailablePageNotice.value = null
}

/** Drops a notice whose module became available on the current node. */
function reconcileUnavailablePage(): void {
  const notice = unavailablePageNotice.value
  if (notice && !blockedPageForPath(notice.path))
    unavailablePageNotice.value = null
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
      reconcileUnavailablePage()
    })
    .catch(() => {
      if (generation !== nodeScopeGeneration())
        return
      // Stay unloaded: an unauthenticated request must retry after login.
      navigation.value = emptyNavigation()
      reconcileUnavailablePage()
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
  unavailablePageNotice.value = null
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
