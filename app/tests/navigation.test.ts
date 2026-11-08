import { beforeEach, describe, expect, mock, test } from 'bun:test'
import { ref } from 'vue'

Object.assign(globalThis, { ref })

function emptyNavigation() {
  return {
    node_kind: 'full',
    features: {},
    menus: [],
    pages: [],
    unsupported_pages: [],
  }
}

const navigationRequest = mock(() => Promise.resolve(emptyNavigation()))
mock.module('../src/api/modules', () => ({
  default: { navigation: navigationRequest },
}))

const { resetNodeScope } = await import('../src/lib/node/nodeScope')
const {
  blockedPageForPath,
  dismissUnavailablePage,
  isModuleFeatureEnabled,
  isPageEnabled,
  isRouteSupported,
  loadNavigation,
  navigation,
  noteUnavailablePage,
  pageForPath,
  refreshNavigation,
  unavailablePageNotice,
} = await import('../src/lib/node/navigation')

function page(path: string, module: string, enabled = true) {
  return { path, module, enabled }
}

function setPages(pages: Array<ReturnType<typeof page>>) {
  navigation.value = {
    ...emptyNavigation(),
    pages,
  }
}

beforeEach(() => {
  resetNodeScope()
  navigationRequest.mockReset()
  navigationRequest.mockImplementation(() => Promise.resolve(emptyNavigation()))
})

describe('navigation store', () => {
  test('loads once and applies features and supported pages', async () => {
    const payload = {
      node_kind: 'runtime',
      features: {
        dashboard: false,
        nginx_log: true,
      },
      menus: [
        {
          module: 'demo',
          path: '/demo',
          title: 'Demo',
        },
      ],
      pages: [],
      unsupported_pages: ['backup'],
    }
    navigationRequest.mockImplementation(() => Promise.resolve(payload))

    await loadNavigation()
    expect(navigationRequest).toHaveBeenCalledTimes(1)
    expect(navigation.value.node_kind).toBe('runtime')
    expect(isModuleFeatureEnabled('dashboard')).toBe(false)
    expect(isModuleFeatureEnabled('nginx_log')).toBe(true)
    // An unknown feature stays available so a new core does not hide a page.
    expect(isModuleFeatureEnabled('unknown')).toBe(true)
    expect(isRouteSupported('/backup')).toBe(false)
    expect(isRouteSupported('/sites/list')).toBe(true)

    // Cached: a second navigation does not ask again.
    await loadNavigation()
    expect(navigationRequest).toHaveBeenCalledTimes(1)
  })

  test('refreshNavigation reloads and a node switch invalidates the cache', async () => {
    await loadNavigation()
    expect(navigationRequest).toHaveBeenCalledTimes(1)

    await refreshNavigation()
    expect(navigationRequest).toHaveBeenCalledTimes(2)

    resetNodeScope()
    await loadNavigation()
    expect(navigationRequest).toHaveBeenCalledTimes(3)
  })

  test('a failure leaves the store unloaded so the next navigation retries', async () => {
    navigationRequest.mockImplementationOnce(() => Promise.reject(new Error('offline')))
    await loadNavigation()
    expect(isRouteSupported('/backup')).toBe(true)

    await loadNavigation()
    expect(navigationRequest).toHaveBeenCalledTimes(2)
  })

  test('a response for the previous node is dropped', async () => {
    let resolveRequest!: (value: ReturnType<typeof emptyNavigation>) => void
    navigationRequest.mockImplementationOnce(() => new Promise(resolve => {
      resolveRequest = resolve
    }))
    const pending = loadNavigation()
    resetNodeScope()
    resolveRequest({
      node_kind: 'runtime',
      features: { dashboard: false },
      menus: [],
      pages: [],
      unsupported_pages: ['backup'],
    })
    await pending
    expect(navigation.value.features.dashboard).toBeUndefined()
  })
})

describe('pageForPath', () => {
  test('matches the longest page prefix', () => {
    setPages([
      page('/sites', 'nginx-management'),
      page('/sites/advanced', 'advanced-sites'),
      page('/dashboard', 'metrics-display', false),
    ])

    expect(pageForPath('/sites/list')?.module).toBe('nginx-management')
    expect(pageForPath('/sites/advanced')?.module).toBe('advanced-sites')
    expect(pageForPath('/sites/advanced/edit')?.module).toBe('advanced-sites')
    // A page owns its subtree but not a sibling sharing the same prefix.
    expect(pageForPath('/sitesx')).toBeUndefined()
    expect(pageForPath('/dashboard')?.module).toBe('metrics-display')
    expect(pageForPath('/')).toBeUndefined()
  })

  test('ignores a trailing slash on the page path', () => {
    setPages([
      page('/notifications/', 'notify', false),
    ])

    expect(pageForPath('/notifications')?.module).toBe('notify')
    expect(pageForPath('/notifications/list')?.module).toBe('notify')
  })
})

describe('page availability', () => {
  test('blocks only pages whose module is not installed or enabled', () => {
    setPages([
      page('/dashboard', 'metrics-display', false),
      page('/notifications', 'notify', true),
    ])

    expect(isPageEnabled('/dashboard')).toBe(false)
    expect(isPageEnabled('/notifications')).toBe(true)
    // A route no module owns stays reachable.
    expect(isPageEnabled('/sites/list')).toBe(true)

    expect(blockedPageForPath('/dashboard')?.module).toBe('metrics-display')
    expect(blockedPageForPath('/notifications')).toBeUndefined()
    expect(blockedPageForPath('/sites/list')).toBeUndefined()
  })
})

describe('unavailable page notice', () => {
  beforeEach(() => {
    setPages([
      page('/dashboard', 'metrics-display', false),
      page('/notifications', 'notify'),
    ])
  })

  test('names the requested page and the module that restores it', () => {
    expect(noteUnavailablePage('/dashboard', 'Dashboard')).toBe(true)
    expect(unavailablePageNotice.value).toEqual({
      path: '/dashboard',
      title: 'Dashboard',
      module: 'metrics-display',
    })

    dismissUnavailablePage()
    expect(unavailablePageNotice.value).toBeNull()
  })

  test('falls back to the path when the router has no title', () => {
    noteUnavailablePage('/dashboard')

    expect(unavailablePageNotice.value?.title).toBe('/dashboard')
  })

  test('a reachable page clears a stale notice', () => {
    noteUnavailablePage('/dashboard', 'Dashboard')

    expect(noteUnavailablePage('/notifications', 'Notifications')).toBe(false)
    expect(unavailablePageNotice.value).toBeNull()
  })

  test('refreshing navigation clears the notice once the module is enabled', async () => {
    navigationRequest.mockImplementation(() => Promise.resolve({
      ...emptyNavigation(),
      pages: [
        page('/dashboard', 'metrics-display', false),
      ],
    }))
    await loadNavigation()
    noteUnavailablePage('/dashboard', 'Dashboard')
    expect(unavailablePageNotice.value?.module).toBe('metrics-display')

    navigationRequest.mockImplementation(() => Promise.resolve({
      ...emptyNavigation(),
      pages: [
        page('/dashboard', 'metrics-display', true),
      ],
    }))
    await refreshNavigation()
    expect(unavailablePageNotice.value).toBeNull()
  })

  test('a node switch drops the notice', () => {
    noteUnavailablePage('/dashboard', 'Dashboard')
    expect(unavailablePageNotice.value).not.toBeNull()

    resetNodeScope()

    expect(unavailablePageNotice.value).toBeNull()
  })
})
