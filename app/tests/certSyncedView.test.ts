import type { Cert } from '@/api/cert'
import { describe, expect, test } from 'bun:test'

function fakeGettext(message: string, args?: Record<string, unknown>) {
  return message.replace(/%\{(\w+)\}/g, (_, key: string) => String(args?.[key] ?? `%{${key}}`))
}
Object.assign(globalThis, { $gettext: fakeGettext })

const { certEditorManagement, certListRenewalDisplay, certRenewalDisplayLabel, isCertSyncedToNode }
  = await import('../src/views/certificate/agentNode')

type SyncedCertFields = Pick<Cert, 'sync_node_ids' | 'delegated_node_id'>

function nodeCert(overrides: Partial<SyncedCertFields> = {}): SyncedCertFields {
  return {
    sync_node_ids: [],
    ...overrides,
  }
}

describe('certificate synced to a standalone agent', () => {
  test('a sync target of the node counts as synced', () => {
    expect(isCertSyncedToNode(nodeCert({
      sync_node_ids: [7, 9],
    }), 7)).toBe(true)
    expect(isCertSyncedToNode(nodeCert({
      sync_node_ids: [9],
    }), 7)).toBe(false)
    expect(isCertSyncedToNode(nodeCert(), 7)).toBe(false)
  })

  test('a certificate issued for the node counts as synced', () => {
    expect(isCertSyncedToNode(nodeCert({ delegated_node_id: 7 }), 7)).toBe(true)
    expect(isCertSyncedToNode(nodeCert({ delegated_node_id: 9 }), 7)).toBe(false)
  })

  test('no certificate and no selected node are never synced', () => {
    expect(isCertSyncedToNode(undefined, 7)).toBe(false)
    expect(isCertSyncedToNode(nodeCert({
      sync_node_ids: [7],
    }), 0)).toBe(false)
  })

  test('the node-scoped list is delivered by this instance', () => {
    // The backend scope is authoritative: every row belongs to the node.
    expect(certListRenewalDisplay(true, nodeCert({
      sync_node_ids: [7],
    }), 7, 'node')).toBe('synced')
    expect(certListRenewalDisplay(true, nodeCert({
      sync_node_ids: [9],
    }), 7, 'node')).toBe('synced')
    expect(certListRenewalDisplay(true, undefined, 7, 'node')).toBe('synced')
  })

  test('the full list keeps the method of certificates of other nodes', () => {
    const syncedHere = nodeCert({
      sync_node_ids: [7],
    })
    const syncedElsewhere = nodeCert({
      sync_node_ids: [9],
    })

    expect(certListRenewalDisplay(true, syncedHere, 7, undefined)).toBe('synced')
    expect(certListRenewalDisplay(true, nodeCert({ delegated_node_id: 7 }), 7, undefined)).toBe('synced')
    expect(certListRenewalDisplay(true, syncedElsewhere, 7, undefined)).toBe('local')
    expect(certListRenewalDisplay(true, undefined, 7, undefined)).toBe('local')
  })

  test('a full instance never shows the synced delivery', () => {
    expect(certListRenewalDisplay(false, nodeCert({
      sync_node_ids: [7],
    }), 7, undefined)).toBe('local')
    expect(certListRenewalDisplay(false, nodeCert({
      sync_node_ids: [7],
    }), 7, 'node')).toBe('local')
  })

  test('the label names the delivery on an agent and the method elsewhere', () => {
    expect(certRenewalDisplayLabel('synced', 'dns01', 'Cloudflare')).toBe('Synced from this instance')
    expect(certRenewalDisplayLabel('local', 'dns01', 'Cloudflare')).toBe('DNS validation · Cloudflare')
    expect(certRenewalDisplayLabel('local', 'http01')).toBe('HTTP validation')
    expect(certRenewalDisplayLabel('local', 'sync')).toBe('Synced from another node')
    expect(certRenewalDisplayLabel('local')).toBe('Upload')
  })

  test('a synced self-signed certificate shows no issuance form', () => {
    // The synced presentation wins over both forms.
    expect(certEditorManagement(false, true, true, true)).toBe('none')
    expect(certEditorManagement(true, false, false, true)).toBe('none')
  })

  test('the issuance form of other views is unchanged', () => {
    expect(certEditorManagement(false, true, true, false)).toBe('self_signed')
    expect(certEditorManagement(true, false, false, false)).toBe('acme')
    // A self-signed record whose payload is still loading has no form yet.
    expect(certEditorManagement(false, true, false, false)).toBe('none')
    expect(certEditorManagement(false, false, false, false)).toBe('none')
  })
})
