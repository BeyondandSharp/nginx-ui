import type { AgentInfo } from '@/api/agent'
import { describe, expect, test } from 'bun:test'
import {
  isStandaloneAgent,
  supportsAccessControl,
  supportsDNSRecords,
  supportsHTTPSOnboarding,
  supportsLogIndex,
  supportsNamespaces,
  supportsSiteLogs,
  supportsSiteMaintenance,
} from '@/views/site/siteCapabilities'

// The site-page gates only rely on the UI capabilities the controller maps for
// a standalone agent (CONTRACT.md §2.3) plus the protocol number, so the
// fixtures mirror the info responses of the three node kinds.

function fullInstance(): AgentInfo {
  return {
    agent_mode: false,
    agent_protocol: 0,
    version: '3.0.6',
    capabilities: null,
  }
}

// The legacy full-binary agent mode (protocol 1) serves every page itself.
function legacyAgent(): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 1,
    version: '3.0.6',
    capabilities: [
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
      'plugins',
      'access_lists',
      'namespaces',
      'site_navigation',
      'site_maintenance',
      'nginx_performance',
      'logs_index',
    ],
  }
}

// What the controller reports for a standalone agent: printer capabilities
// mapped onto UI capabilities. `logs_index`, `namespaces`, `dns`,
// `access_lists`, `site_maintenance`, `site_navigation` and `plugins` are
// deliberately absent.
function standaloneAgent(): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities: [
      'acme',
      'analytic',
      'config',
      'logs',
      'nginx',
      'self_check',
      'sites',
      'upstream',
    ],
  }
}

describe('isStandaloneAgent', () => {
  test('only protocol 2 agents are standalone', () => {
    expect(isStandaloneAgent(standaloneAgent())).toBe(true)
    expect(isStandaloneAgent(legacyAgent())).toBe(false)
    expect(isStandaloneAgent(fullInstance())).toBe(false)
  })

  test('accepts a later protocol from the same contract', () => {
    expect(isStandaloneAgent({
      ...standaloneAgent(),
      agent_protocol: 3,
    })).toBe(true)
  })

  test('treats unknown info as a full instance', () => {
    expect(isStandaloneAgent(undefined)).toBe(false)
    expect(isStandaloneAgent(null)).toBe(false)
    // A full instance never reports agent mode, even with a protocol number.
    expect(isStandaloneAgent({
      ...fullInstance(),
      agent_protocol: 2,
    })).toBe(false)
  })
})

describe('site feature gates', () => {
  const gates = [
    ['namespaces', supportsNamespaces],
    ['dns', supportsDNSRecords],
    ['access_lists', supportsAccessControl],
    ['site_maintenance', supportsSiteMaintenance],
    ['logs_index', supportsLogIndex],
  ] as const

  test('a full instance supports every site feature', () => {
    for (const [, gate] of gates)
      expect(gate(fullInstance())).toBe(true)
  })

  test('unknown info keeps every page so a failed info request hides nothing', () => {
    for (const [, gate] of gates)
      expect(gate(undefined)).toBe(true)
  })

  test('a legacy agent keeps the features it serves itself', () => {
    for (const [, gate] of gates)
      expect(gate(legacyAgent())).toBe(true)
  })

  test('a standalone agent hides the node-database features', () => {
    for (const [, gate] of gates)
      expect(gate(standaloneAgent())).toBe(false)
  })

  test('a standalone agent keeps the log entry the controller serves locally', () => {
    // `logs` is mapped for a standalone agent, so the site log links stay.
    expect(supportsSiteLogs(standaloneAgent())).toBe(true)
    expect(supportsSiteLogs(legacyAgent())).toBe(true)
    expect(supportsSiteLogs(fullInstance())).toBe(true)
  })
})

describe('HTTPS onboarding gate', () => {
  test('is hidden for a standalone agent, which serves no onboarding endpoint', () => {
    expect(supportsHTTPSOnboarding(standaloneAgent())).toBe(false)
  })

  test('stays available for the local instance and the proxied full instance', () => {
    expect(supportsHTTPSOnboarding(fullInstance())).toBe(true)
    expect(supportsHTTPSOnboarding(legacyAgent())).toBe(true)
    expect(supportsHTTPSOnboarding(undefined)).toBe(true)
  })
})
