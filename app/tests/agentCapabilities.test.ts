import type { AgentInfo } from '@/api/agent'
import { describe, expect, test } from 'bun:test'
import { AGENT_CAPABILITIES, SUPPORTED_AGENT_PROTOCOLS } from '@/api/agent'
import { supportsCapabilities, supportsCapability } from '@/lib/node/capabilities'
import { dashboardRoutes } from '@/routes/modules/dashboard'
import { preferenceRoutes } from '@/routes/modules/preference'
import { sitesRoutes } from '@/routes/modules/sites'
import { systemRoutes } from '@/routes/modules/system'

/**
 * UI capabilities the controller maps onto a standalone agent (protocol 2),
 * see design/CONTRACT.md §2.3. `logs_index`, `site_navigation` and
 * `nginx_performance` are deliberately absent: the agent neither indexes logs
 * nor serves the site navigation or nginx performance APIs. `upgrade` is also
 * absent in M1: the controller only maps it once the M2 upgrade endpoints
 * exist, so the upgrade page stays hidden until then.
 */
const STANDALONE_AGENT_CAPABILITIES = [
  'acme',
  'analytic',
  'config',
  'logs',
  'nginx',
  'self_check',
  'sites',
  'upstream',
]

function standaloneAgentInfo(): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities: [...STANDALONE_AGENT_CAPABILITIES],
  }
}

function fullInstanceInfo(): AgentInfo {
  return {
    agent_mode: false,
    agent_protocol: 0,
    version: '3.0.6',
    capabilities: null,
  }
}

/** Finds the meta.capabilities of a route by name, including children. */
function routeCapabilities(routes: typeof dashboardRoutes, name: string): string[] {
  for (const route of routes) {
    if (route.name === name)
      return route.meta?.capabilities ?? []

    const child = route.children?.find(item => item.name === name)
    if (child)
      return child.meta?.capabilities ?? []
  }

  throw new Error(`route not found: ${name}`)
}

describe('agent capability names', () => {
  test('lists every node-side feature the backend may advertise', () => {
    expect([...AGENT_CAPABILITIES]).toEqual([
      'analytic',
      'nginx',
      'config',
      'sites',
      'streams',
      'snippets',
      'upstream',
      'settings',
      'self_check',
      'acme',
      'dns',
      'security',
      'logs',
      'terminal',
      'ingress',
      'backup',
      'restore',
      'plugins',
      'access_lists',
      'namespaces',
      'upgrade',
      'logs_index',
      'site_navigation',
      'site_maintenance',
      'nginx_performance',
    ])
  })

  test('keeps controller-only features out of the list', () => {
    for (const capability of [
      'notifications',
      'license',
      'users',
      'host_setup',
      'openai',
      'controller',
    ])
      expect([...AGENT_CAPABILITIES]).not.toContain(capability)
  })

  test('does not repeat a capability', () => {
    expect(new Set(AGENT_CAPABILITIES).size).toBe(AGENT_CAPABILITIES.length)
  })

  test('keeps UI-only capabilities out of the standalone agent mapping', () => {
    // A standalone agent has no log index, node database or stub_status
    // collectors, so the controller never maps these onto it.
    for (const capability of [
      'logs_index',
      'site_navigation',
      'site_maintenance',
      'nginx_performance',
    ])
      expect([...STANDALONE_AGENT_CAPABILITIES]).not.toContain(capability)
  })

  test('keeps controller-only route capabilities out of the list', () => {
    // Routes such as users, licenses, host SSH setup and backup restore are
    // served by the controller alone, so they never reach a node.
    for (const capability of [
      'users',
      'license',
      'host_setup',
      'backup_restore',
      'external_notify',
    ])
      expect([...AGENT_CAPABILITIES]).not.toContain(capability)
  })
})

describe('supported agent protocols', () => {
  test('accepts the legacy and the standalone agent protocol', () => {
    expect([...SUPPORTED_AGENT_PROTOCOLS]).toEqual([1, 2])
  })
})

describe('capability gating', () => {
  test('allows everything for a full instance', () => {
    expect(supportsCapability(fullInstanceInfo(), 'sites')).toBe(true)
    expect(supportsCapability(fullInstanceInfo(), 'site_navigation')).toBe(true)
  })

  test('allows everything while the info is unknown', () => {
    expect(supportsCapability(undefined, 'terminal')).toBe(true)
    expect(supportsCapability(null, 'terminal')).toBe(true)
  })

  test('allows everything for an agent that reports capabilities: null', () => {
    const info: AgentInfo = {
      ...standaloneAgentInfo(),
      capabilities: null,
    }
    expect(supportsCapability(info, 'terminal')).toBe(true)
  })

  test('allows only the advertised capabilities of an agent', () => {
    const info = standaloneAgentInfo()
    expect(supportsCapability(info, 'sites')).toBe(true)
    expect(supportsCapability(info, 'site_navigation')).toBe(false)
    expect(supportsCapability(info, 'nginx_performance')).toBe(false)
    expect(supportsCapability(info, 'logs_index')).toBe(false)
    expect(supportsCapability(info, 'settings')).toBe(false)
    // M1: upgrade interfaces land in M2.
    expect(supportsCapability(info, 'upgrade')).toBe(false)
  })

  test('requires every capability of a route', () => {
    const info = standaloneAgentInfo()
    expect(supportsCapabilities(info, ['sites'])).toBe(true)
    expect(supportsCapabilities(info, ['sites', 'namespaces'])).toBe(false)
    expect(supportsCapabilities(info, [])).toBe(true)
  })
})

describe('route gates', () => {
  const agent = standaloneAgentInfo()
  const full = fullInstanceInfo()

  test('keeps the pages a standalone agent serves', () => {
    for (const [routes, name] of [
      [sitesRoutes, 'Manage Sites'],
      [dashboardRoutes, 'Dashboard'],
      [systemRoutes, 'Self Check'],
    ] as const) {
      expect(supportsCapabilities(agent, routeCapabilities(routes, name))).toBe(true)
    }
  })

  test('hides the pages a standalone agent cannot serve', () => {
    for (const [routes, name] of [
      [sitesRoutes, 'Snippets'],
      [dashboardRoutes, 'SiteNavigation'],
      [dashboardRoutes, 'NginxPerformance'],
      [preferenceRoutes, 'Preference'],
      [systemRoutes, 'Plugins'],
      // M1: the controller does not map `upgrade` yet.
      [systemRoutes, 'Upgrade'],
    ] as const) {
      expect(supportsCapabilities(agent, routeCapabilities(routes, name))).toBe(false)
    }
  })

  test('opens the upgrade page once the M2 agent advertises upgrade', () => {
    const m2Agent: AgentInfo = {
      ...standaloneAgentInfo(),
      capabilities: [...STANDALONE_AGENT_CAPABILITIES, 'upgrade'],
    }
    expect(supportsCapabilities(m2Agent, routeCapabilities(systemRoutes, 'Upgrade'))).toBe(true)
  })

  test('keeps every page for a full instance', () => {
    expect(supportsCapabilities(full, routeCapabilities(dashboardRoutes, 'SiteNavigation'))).toBe(true)
    expect(supportsCapabilities(full, routeCapabilities(dashboardRoutes, 'NginxPerformance'))).toBe(true)
    expect(supportsCapabilities(full, routeCapabilities(preferenceRoutes, 'Preference'))).toBe(true)
  })
})
