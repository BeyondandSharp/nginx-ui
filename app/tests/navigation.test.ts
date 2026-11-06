import { beforeEach, describe, expect, mock, test } from 'bun:test'
import { ref } from 'vue'

Object.assign(globalThis, { ref })

function emptyNavigation() {
  return {
    node_kind: 'full',
    features: {},
    menus: [],
    unsupported_pages: [],
  }
}

const navigationRequest = mock(() => Promise.resolve(emptyNavigation()))
mock.module('../src/api/modules', () => ({
  default: { navigation: navigationRequest },
}))

const { resetNodeScope } = await import('../src/lib/node/nodeScope')
const { featureForPath, isModuleFeatureEnabled, isRouteSupported, loadNavigation, navigation, refreshNavigation } = await import('../src/lib/node/navigation')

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
      unsupported_pages: ['backup'],
    })
    await pending
    expect(navigation.value.features.dashboard).toBeUndefined()
  })
})

describe('featureForPath', () => {
  test('maps pages to the feature that gates them', () => {
    expect(featureForPath('/system/self_check')).toBe('selfcheck')
    expect(featureForPath('/nginx_log/access')).toBe('nginx_log')
    expect(featureForPath('/dns/domains')).toBe('dns')
    expect(featureForPath('/certificates/list')).toBe('certificates')
    expect(featureForPath('/sites/list')).toBe('')
  })
})
