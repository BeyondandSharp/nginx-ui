import type { AgentInfo } from '@/api/agent'
import { describe, expect, test } from 'bun:test'
import { supportsUpstreamDiscovery } from '@/views/upstream/upstreamCapabilities'

function fullInstance(): AgentInfo {
  return {
    agent_mode: false,
    agent_protocol: 0,
    version: '3.0.6',
    capabilities: null,
  }
}

function legacyAgent(): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 1,
    version: '3.0.6',
    capabilities: ['upstream', 'plugins', 'sites'],
  }
}

// The controller maps `probe` onto `upstream` but never maps `plugins` for a
// standalone agent, which runs no plugins.
function standaloneAgent(): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities: [
      'analytic',
      'acme',
      'config',
      'logs',
      'nginx',
      'self_check',
      'sites',
      'upstream',
    ],
  }
}

describe('supportsUpstreamDiscovery', () => {
  test('a full instance runs the discovery plugins locally', () => {
    expect(supportsUpstreamDiscovery(fullInstance())).toBe(true)
  })

  test('unknown info keeps the region visible', () => {
    expect(supportsUpstreamDiscovery(undefined)).toBe(true)
    expect(supportsUpstreamDiscovery(null)).toBe(true)
  })

  test('a legacy agent keeps the discovery region it serves itself', () => {
    expect(supportsUpstreamDiscovery(legacyAgent())).toBe(true)
  })

  test('a standalone agent hides service discovery', () => {
    expect(supportsUpstreamDiscovery(standaloneAgent())).toBe(false)
  })
})
