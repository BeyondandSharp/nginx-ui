import { describe, expect, test } from 'bun:test'
import { supportsCapabilities, supportsCapability } from '@/lib/node/capabilities'
import { nginxLogRoutes } from '@/routes/modules/nginx_log'
import {
  defaultLogView,
  indexedLogViews,
  LOGS_INDEX_CAPABILITY,
  resolveLogView,
  shouldLoadLogIndexingStatus,
  showsLogListEntry,
  showsLogViewToggle,
} from '@/views/nginx_log/logViewGate'

function standaloneAgent(capabilities: string[]) {
  return {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities,
  }
}

describe('log views by capability', () => {
  test('a full instance keeps the structured default for access logs', () => {
    expect(defaultLogView(true, false)).toBe('structured')
    expect(defaultLogView(true, true)).toBe('raw')
  })

  test('a node without the index opens raw, even for access logs', () => {
    expect(defaultLogView(false, false)).toBe('raw')
    expect(defaultLogView(false, true)).toBe('raw')
  })

  test('only a node with the index is asked for its index status', () => {
    expect(shouldLoadLogIndexingStatus(true)).toBe(true)
    expect(shouldLoadLogIndexingStatus(false)).toBe(false)
  })

  test('an indexed request is refused without the index', () => {
    expect(resolveLogView('structured', { supportsIndexedViews: false, isErrorLog: false })).toBe('raw')
    expect(resolveLogView('dashboard', { supportsIndexedViews: false, isErrorLog: false })).toBe('raw')
    expect(resolveLogView('structured', { supportsIndexedViews: true, isErrorLog: false })).toBe('structured')
  })

  test('an error log never opens the traffic dashboard', () => {
    expect(resolveLogView('dashboard', { supportsIndexedViews: true, isErrorLog: true })).toBe('raw')
  })

  test('a plugin view and the raw view survive the gate', () => {
    expect(resolveLogView('raw', { supportsIndexedViews: false, isErrorLog: false })).toBe('raw')
    expect(resolveLogView('com.example.view', { supportsIndexedViews: false, isErrorLog: false })).toBe('com.example.view')
  })

  test('offers no indexed views without the index', () => {
    expect(indexedLogViews(true, false)).toEqual(['structured', 'dashboard'])
    expect(indexedLogViews(true, true)).toEqual(['structured'])
    expect(indexedLogViews(false, false)).toEqual([])
    expect(indexedLogViews(false, true)).toEqual([])
  })
})

describe('log view switch visibility', () => {
  test('a full instance with the index shows the switch', () => {
    expect(showsLogViewToggle({
      supportsIndexedViews: true,
      isErrorLog: false,
      indexingEnabled: true,
      hasPluginViews: false,
    })).toBe(true)
  })

  test('an error log without its index hides the switch unless a plugin adds a view', () => {
    expect(showsLogViewToggle({
      supportsIndexedViews: true,
      isErrorLog: true,
      indexingEnabled: false,
      hasPluginViews: false,
    })).toBe(false)
    expect(showsLogViewToggle({
      supportsIndexedViews: true,
      isErrorLog: true,
      indexingEnabled: false,
      hasPluginViews: true,
    })).toBe(true)
  })

  test('a node without the index has nothing to switch between', () => {
    expect(showsLogViewToggle({
      supportsIndexedViews: false,
      isErrorLog: false,
      indexingEnabled: null,
      hasPluginViews: false,
    })).toBe(false)
  })
})

describe('log home cards', () => {
  test('the Log List card follows the index capability', () => {
    expect(showsLogListEntry(true)).toBe(true)
    expect(showsLogListEntry(false)).toBe(false)
  })
})

describe('log route gates', () => {
  function routeCapabilities(name: string): string[] {
    const parent = nginxLogRoutes.find(route => route.name === 'Nginx Log')
    if (!parent)
      throw new Error('Nginx Log route not found')

    if (parent.name === name)
      return parent.meta?.capabilities ?? []

    const child = parent.children?.find(item => item.name === name)
    if (!child)
      throw new Error(`route not found: ${name}`)

    return child.meta?.capabilities ?? []
  }

  test('the log home still requires the logs capability', () => {
    expect(routeCapabilities('Nginx Log')).toEqual(['logs'])
  })

  test('the raw log pages stay reachable on a standalone agent', () => {
    for (const name of ['Access Logs', 'Error Logs', 'Site Logs']) {
      const required = routeCapabilities(name)
      expect(required).not.toContain(LOGS_INDEX_CAPABILITY)
    }
  })

  test('Log List requires the index capability on top of logs', () => {
    const required = [
      ...routeCapabilities('Nginx Log'),
      ...routeCapabilities('Log List'),
    ]
    expect(required).toContain('logs')
    expect(required).toContain(LOGS_INDEX_CAPABILITY)

    const agent = standaloneAgent(['logs', 'acme'])
    expect(supportsCapability(agent, 'logs')).toBe(true)
    expect(supportsCapabilities(agent, required)).toBe(false)

    const indexedAgent = standaloneAgent(['logs', 'logs_index'])
    expect(supportsCapabilities(indexedAgent, required)).toBe(true)
  })
})
