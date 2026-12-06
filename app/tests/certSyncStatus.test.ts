import type { Cert, CertSyncStatus } from '@/api/cert'
import { describe, expect, test } from 'bun:test'
import { AGENT_CAPABILITIES } from '@/api/agent'
import {
  CERT_SYNC_STATES,
  certBelongsToNode,
  certSyncDisplayState,
  certSyncStateFromHttpStatus,
  certSyncStateLabel,
  certSyncStateTone,
  certSyncUnmanagedCount,
  shouldShowCertSyncStatus,
} from '@/views/certificate/certSyncStatus'

function certificate(overrides: Partial<Cert> = {}): Cert {
  return {
    id: 7,
    name: 'example.com',
    domains: ['example.com'],
    delegated_node_id: 0,
    sync_node_ids: [],
    ...overrides,
  } as Cert
}

function status(overrides: Partial<CertSyncStatus> = {}): CertSyncStatus {
  return {
    node_id: 1,
    cert_id: 7,
    state: 'synced',
    ...overrides,
  }
}

describe('sync state presentation', () => {
  test('labels every state the design defines', () => {
    expect(CERT_SYNC_STATES).toEqual([
      'synced',
      'drift',
      'missing',
      'unmanaged',
      'offline',
    ])
    expect(certSyncStateLabel('synced')).toBe('In sync')
    expect(certSyncStateLabel('drift')).toBe('Out of sync')
    expect(certSyncStateLabel('missing')).toBe('Missing on the node')
    expect(certSyncStateLabel('unmanaged')).toBe('Not managed here')
    expect(certSyncStateLabel('offline')).toBe('Node offline')
  })

  test('maps states to a severity tone', () => {
    expect(certSyncStateTone('synced')).toBe('success')
    expect(certSyncStateTone('drift')).toBe('warning')
    expect(certSyncStateTone('missing')).toBe('error')
    expect(certSyncStateTone('unmanaged')).toBe('default')
    expect(certSyncStateTone('offline')).toBe('error')
  })
})

describe('certificate ownership of a node', () => {
  test('a delegated certificate belongs to the node it was issued for', () => {
    expect(certBelongsToNode(certificate({ delegated_node_id: 3 }), 3)).toBe(true)
    expect(certBelongsToNode(certificate({ delegated_node_id: 3 }), 4)).toBe(false)
  })

  test('a synced certificate belongs to every explicit sync target', () => {
    expect(certBelongsToNode(certificate({
      sync_node_ids: [1, 2],
    }), 2)).toBe(true)
    expect(certBelongsToNode(certificate({
      sync_node_ids: [1],
    }), 2)).toBe(false)
  })

  test('ignores a missing certificate or node', () => {
    expect(certBelongsToNode(undefined, 1)).toBe(false)
    expect(certBelongsToNode(certificate(), 0)).toBe(false)
  })
})

describe('when the sync card asks the controller', () => {
  const standalone = {
    agent_mode: true,
    agent_protocol: 2,
    version: 'dev',
    capabilities: ['acme'],
  }

  test('only for a standalone agent and its own certificate', () => {
    expect(shouldShowCertSyncStatus(standalone, certificate({
      sync_node_ids: [1],
    }), 1)).toBe(true)
    expect(shouldShowCertSyncStatus(standalone, certificate({ delegated_node_id: 1 }), 1)).toBe(true)
  })

  test('not for a certificate of another node', () => {
    expect(shouldShowCertSyncStatus(standalone, certificate({
      sync_node_ids: [2],
    }), 1)).toBe(false)
  })

  test('not for a full instance or a legacy agent', () => {
    expect(shouldShowCertSyncStatus({ ...standalone, agent_mode: false, agent_protocol: 0 }, certificate({
      sync_node_ids: [1],
    }), 1)).toBe(false)
    expect(shouldShowCertSyncStatus({ ...standalone, agent_protocol: 1 }, certificate({
      sync_node_ids: [1],
    }), 1)).toBe(false)
    expect(shouldShowCertSyncStatus(undefined, certificate({
      sync_node_ids: [1],
    }), 1)).toBe(false)
  })

  test('not before the record exists', () => {
    expect(shouldShowCertSyncStatus(standalone, certificate({
      id: 0,
      sync_node_ids: [1],
    }), 1)).toBe(false)
  })
})

describe('state from a failed request', () => {
  test('only an unreachable node becomes offline', () => {
    expect(certSyncStateFromHttpStatus(502)).toBe('offline')
    expect(certSyncStateFromHttpStatus(503)).toBe('offline')
    expect(certSyncStateFromHttpStatus(504)).toBe('offline')
  })

  test('other failures stay errors instead of pretending the node is offline', () => {
    expect(certSyncStateFromHttpStatus(400)).toBeUndefined()
    expect(certSyncStateFromHttpStatus(500)).toBeUndefined()
    expect(certSyncStateFromHttpStatus(501)).toBeUndefined()
    expect(certSyncStateFromHttpStatus(undefined)).toBeUndefined()
  })

  test('prefers the body state over the transport failure', () => {
    expect(certSyncDisplayState(status({ state: 'synced' }), undefined)).toBe('synced')
    expect(certSyncDisplayState(status({ state: 'drift' }), 503)).toBe('drift')
    expect(certSyncDisplayState(undefined, 503)).toBe('offline')
    expect(certSyncDisplayState(undefined, 501)).toBeUndefined()
  })
})

describe('unmanaged records', () => {
  test('reports the count the controller sends', () => {
    expect(certSyncUnmanagedCount(status({ unmanaged_count: 4 }))).toBe(4)
    expect(certSyncUnmanagedCount(status())).toBe(0)
    expect(certSyncUnmanagedCount(undefined)).toBe(0)
  })
})

describe('capability vocabulary', () => {
  test('logs_index stays a UI capability of the controller', () => {
    expect([...AGENT_CAPABILITIES]).toContain('logs_index')
  })
})
