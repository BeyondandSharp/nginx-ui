import type { AgentInfo } from '../src/api/agent'
import type { AnalyticNode } from '../src/api/node'
import { describe, expect, test } from 'bun:test'
import { defineStore } from 'pinia'
import { computed, ref, shallowRef } from 'vue'

// The store module builds its Pinia definition at import time, so the Vue
// auto-imports it relies on and the browser globals its dependencies read have
// to exist before the dynamic import below. Only `mergeNodeSnapshot` is used,
// the store itself is never instantiated.
function memoryStorage() {
  return {
    getItem: () => null,
    setItem() {},
    removeItem() {},
  }
}

Object.assign(globalThis, {
  defineStore,
  computed,
  ref,
  shallowRef,
  window: Object.assign(new EventTarget(), {
    name: '',
    location: { protocol: 'http:', href: 'http://localhost/' },
    sessionStorage: memoryStorage(),
    localStorage: memoryStorage(),
  }),
  localStorage: memoryStorage(),
  sessionStorage: memoryStorage(),
  WebSocket: class {
    static OPEN = 1
    static CONNECTING = 0
    readyState = 3
    close() {}
  },
})

const { mergeNodeSnapshot } = await import('../src/pinia/moudule/nodeAvailability')

type NodeMap = Record<string, Partial<AnalyticNode>>

function fullNode(overrides: Partial<AnalyticNode> = {}): Partial<AnalyticNode> {
  return {
    id: 7,
    name: 'legacy-node',
    url: 'http://10.0.0.7:9000',
    status: true,
    version: '3.0.6',
    ...overrides,
  }
}

function standaloneAgent(overrides: Partial<AnalyticNode> = {}): Partial<AnalyticNode> {
  return fullNode({
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    ...overrides,
  })
}

function agentInfo(overrides: Partial<AgentInfo> = {}): AgentInfo {
  return {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities: null,
    ...overrides,
  }
}

const SELECTED_ID = 7
const PLACEHOLDER = '0'

describe('node map snapshot merge', () => {
  test('re-keys a standalone agent single-entry snapshot onto the selected node', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent(),
      1: fullNode({ id: 1, name: 'other' }),
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: {
        agent_mode: true,
        agent_protocol: 2,
        status: true,
        cpu_percent: 12.5,
      },
    }

    const result = mergeNodeSnapshot(current, snapshot, SELECTED_ID)

    // The record the list loaded keeps its identity and gains the live data.
    expect(result[SELECTED_ID]).toMatchObject({
      id: SELECTED_ID,
      name: 'legacy-node',
      url: 'http://10.0.0.7:9000',
      agent_mode: true,
      agent_protocol: 2,
      cpu_percent: 12.5,
    })
    // The placeholder is gone, so the node is not duplicated.
    expect(result[PLACEHOLDER]).toBeUndefined()
    // Unrelated nodes survive.
    expect(result['1']).toEqual(current['1'])
    expect(Object.keys(result).sort()).toEqual([
      '1',
      String(SELECTED_ID),
    ])
  })

  test('keeps the entry list identity when the snapshot omits id and name', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent(),
    }
    const result = mergeNodeSnapshot(current, {
      [PLACEHOLDER]: { cpu_percent: 3 },
    }, SELECTED_ID)

    expect(result[SELECTED_ID]?.id).toBe(SELECTED_ID)
    expect(result[SELECTED_ID]?.name).toBe('legacy-node')
    expect(result[SELECTED_ID]?.cpu_percent).toBe(3)
  })

  test('does not mutate the current map or the snapshot', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent(),
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { cpu_percent: 1 },
    }

    mergeNodeSnapshot(current, snapshot, SELECTED_ID)

    expect(Object.keys(current)).toEqual([
      String(SELECTED_ID),
    ])
    expect(Object.keys(snapshot)).toEqual([PLACEHOLDER])
    expect(current[SELECTED_ID]?.cpu_percent).toBeUndefined()
  })

  test('keeps a snapshot that already uses the selected id as its key', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent(),
    }
    const snapshot: NodeMap = {
      [SELECTED_ID]: { agent_mode: true, agent_protocol: 2, cpu_percent: 8 },
    }

    const result = mergeNodeSnapshot(current, snapshot, SELECTED_ID)

    expect(result[SELECTED_ID]).toMatchObject({ id: SELECTED_ID, name: 'legacy-node', cpu_percent: 8 })
    expect(Object.keys(result)).toEqual([
      String(SELECTED_ID),
    ])
  })

  test('replaces the map for a full instance', () => {
    const current: NodeMap = {
      [SELECTED_ID]: fullNode(),
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { status: true },
    }

    const result = mergeNodeSnapshot(current, snapshot, SELECTED_ID)

    expect(result).toBe(snapshot)
    expect(result[SELECTED_ID]).toBeUndefined()
  })

  test('replaces the map for a legacy agent that speaks protocol 1', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent({ agent_protocol: 1 }),
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { status: true },
    }

    expect(mergeNodeSnapshot(current, snapshot, SELECTED_ID)).toBe(snapshot)
  })

  test('replaces the map for multi-entry snapshots', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent(),
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { status: true },
      1: { status: true },
    }

    expect(mergeNodeSnapshot(current, snapshot, SELECTED_ID)).toBe(snapshot)
  })

  test('replaces the map for the local instance', () => {
    const current: NodeMap = {
      0: { name: 'Local' },
    }
    const snapshot: NodeMap = {
      1: { status: true },
    }

    expect(mergeNodeSnapshot(current, snapshot, 0)).toBe(snapshot)
  })

  test('replaces the map when the selected node has no list record yet', () => {
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { status: true },
    }

    expect(mergeNodeSnapshot({}, snapshot, SELECTED_ID)).toBe(snapshot)
  })

  test('falls back to the cached agent info when the list record has no protocol yet', () => {
    // What a just-restarted controller returns before the analytic cache has
    // polled the node: the record exists but carries no agent classification.
    const current: NodeMap = {
      [SELECTED_ID]: { id: SELECTED_ID, name: 'main-router', status: true },
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { cpu_percent: 5 },
    }

    const result = mergeNodeSnapshot(current, snapshot, SELECTED_ID, agentInfo())

    expect(result[SELECTED_ID]).toMatchObject({
      id: SELECTED_ID,
      name: 'main-router',
      cpu_percent: 5,
    })
    expect(result[PLACEHOLDER]).toBeUndefined()
  })

  test('falls back to the cached agent info when the record protocol is still zero', () => {
    const current: NodeMap = {
      [SELECTED_ID]: {
        id: SELECTED_ID,
        name: 'main-router',
        agent_mode: false,
        agent_protocol: 0,
      },
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { cpu_percent: 5 },
    }

    const result = mergeNodeSnapshot(current, snapshot, SELECTED_ID, agentInfo())

    expect(result[SELECTED_ID]).toMatchObject({ id: SELECTED_ID, cpu_percent: 5 })
    expect(result[PLACEHOLDER]).toBeUndefined()
  })

  test('replaces the map when neither the record nor the cached info is a standalone agent', () => {
    const current: NodeMap = {
      [SELECTED_ID]: {
        id: SELECTED_ID,
        name: 'main-router',
        agent_mode: true,
        agent_protocol: 1,
      },
    }
    const snapshot: NodeMap = {
      [PLACEHOLDER]: { status: true },
    }

    expect(mergeNodeSnapshot(current, snapshot, SELECTED_ID)).toBe(snapshot)
    expect(mergeNodeSnapshot(current, snapshot, SELECTED_ID, agentInfo({ agent_mode: false, agent_protocol: 0 })))
      .toBe(snapshot)
    expect(mergeNodeSnapshot(current, snapshot, SELECTED_ID, null)).toBe(snapshot)
  })

  test('replaces the map for an empty snapshot', () => {
    const current: NodeMap = {
      [SELECTED_ID]: standaloneAgent(),
    }
    const snapshot: NodeMap = {}

    expect(mergeNodeSnapshot(current, snapshot, SELECTED_ID)).toBe(snapshot)
  })
})
