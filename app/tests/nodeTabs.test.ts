import type { PreferenceSection } from '@/views/preference/sections'
import { describe, expect, test } from 'bun:test'
import { SUPPORTED_AGENT_PROTOCOLS } from '@/api/agent'
import { buildNodeScopeTabs } from '@/components/NodeScopeTabs/tabs'
import { buildPreferenceSections, defaultSectionKey, visibleSections } from '@/views/preference/sections'

Object.assign(globalThis, {
  $gettext: (message: string) => message,
  $pgettext: (_context: string, message: string) => message,
})

function keys(sections: PreferenceSection[]) {
  return sections.map(section => section.key)
}

describe('preference section visibility', () => {
  const sections = buildPreferenceSections()

  test('a local instance shows every section', () => {
    expect(keys(visibleSections(sections))).toEqual(keys(sections))
  })

  test('a remote full instance hides node management only', () => {
    const visible = keys(visibleSections(sections, { isRemote: true }))
    expect(visible).not.toContain('node')
    expect(visible).toContain('server')
    expect(visible).toContain('nginx')
    expect(visible).toHaveLength(sections.length - 1)
  })

  test('an agent gets every node-side section but no controller section', () => {
    const visible = visibleSections(sections, { isRemote: true, isAgent: true })
    expect(keys(visible)).toEqual([
      'http',
      'cert',
      'nginx',
      'plugin',
      'health_check',
      'terminal',
      'logrotate',
      'geolite',
    ])
    expect(visible.every(section => section.scope === 'node')).toBe(true)
    expect(keys(visible)).not.toContain('node')
  })

  test('an agent keeps nginx as its default section', () => {
    expect(defaultSectionKey()).toBe('server')
    expect(defaultSectionKey({ isAgent: false })).toBe('server')
    expect(defaultSectionKey({ isAgent: true })).toBe('nginx')
  })

  test('every node-side section needs the settings capability', () => {
    const nodeSides = sections.filter(section => section.scope === 'node')
    expect(nodeSides.length).toBeGreaterThan(0)
    expect(nodeSides.every(section => section.capability === 'settings')).toBe(true)
    expect(sections.filter(section => section.scope === 'controller')
      .every(section => section.capability === 'controller')).toBe(true)
  })

  test('the node section no longer links to the old nodes page', () => {
    const node = sections.find(section => section.key === 'node')
    expect(node?.link).toBeUndefined()
  })

  test('sections declare where they run and what they need', () => {
    const nginx = sections.find(section => section.key === 'nginx')
    expect(nginx?.scope).toBe('node')
    expect(nginx?.capability).toBe('settings')

    const server = sections.find(section => section.key === 'server')
    expect(server?.scope).toBe('controller')
    expect(server?.capability).toBe('controller')
  })
})

describe('node scope tabs', () => {
  const nodes = [
    {
      id: 1,
      name: 'edge',
      status: true,
      version: '3.0.6',
    },
    {
      id: 2,
      name: 'offline',
      status: false,
      version: '3.0.6',
    },
    {
      id: 3,
      name: 'agent',
      status: true,
      version: '0.1.0',
      agent_mode: true,
      agent_protocol: 2,
    },
    {
      id: 4,
      name: 'old-agent',
      status: true,
      version: '0.1.0',
      agent_mode: true,
      agent_protocol: 3,
    },
    { name: 'without-id', status: true, version: '3.0.6' },
  ]

  const tabs = buildNodeScopeTabs({
    localName: 'Local',
    nodes,
    currentId: 3,
    localVersion: '3.0.6',
    supportedAgentProtocol: SUPPORTED_AGENT_PROTOCOLS,
  })

  test('puts the local instance first and only lists nodes with an id', () => {
    expect(tabs.map(tab => tab.name)).toEqual([
      'Local',
      'edge',
      'offline',
      'agent',
      'old-agent',
    ])
    expect(tabs[0].isLocal).toBe(true)
    expect(tabs[0].blocker).toBeNull()
  })

  test('marks the selected node current', () => {
    expect(tabs.filter(tab => tab.isCurrent).map(tab => tab.name)).toEqual(['agent'])
  })

  test('blocks offline and incompatible nodes, including agents', () => {
    expect(tabs.find(tab => tab.id === 1)?.blocker).toBeNull()
    expect(tabs.find(tab => tab.id === 2)?.blocker).toBe('offline')
    expect(tabs.find(tab => tab.id === 3)?.blocker).toBeNull()
    expect(tabs.find(tab => tab.id === 4)?.blocker).toBe('agent_protocol_mismatch')
  })

  test('falls back to the local instance when no node is current', () => {
    const onlyLocal = buildNodeScopeTabs({ localName: 'Local', localVersion: '3.0.6' })
    expect(onlyLocal).toHaveLength(1)
    expect(onlyLocal[0].isCurrent).toBe(true)
  })
})
