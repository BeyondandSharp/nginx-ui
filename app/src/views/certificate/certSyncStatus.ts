import type { AgentInfo } from '@/api/agent'
import type { Cert, CertSyncState, CertSyncStatus } from '@/api/cert'
import { isStandaloneAgentInfo } from './agentNode'

/**
 * Presentation of the controller/agent/disk consistency of a certificate.
 *
 * The controller reports the state from its own copy of the certificate and
 * the read-only record summary of the node, so the four file-based states are
 * `synced`, `drift`, `missing` and `unmanaged`. `offline` means the node could
 * not be asked at all and is derived from the HTTP status of the request.
 */
export const CERT_SYNC_STATES: CertSyncState[] = [
  'synced',
  'drift',
  'missing',
  'unmanaged',
  'offline',
]

const STATE_LABELS: Record<CertSyncState, string> = {
  synced: 'In sync',
  drift: 'Out of sync',
  missing: 'Missing on the node',
  unmanaged: 'Not managed here',
  offline: 'Node offline',
}

export type CertSyncStateTone = 'success' | 'warning' | 'error' | 'default'

const STATE_TONES: Record<CertSyncState, CertSyncStateTone> = {
  synced: 'success',
  drift: 'warning',
  missing: 'error',
  unmanaged: 'default',
  offline: 'error',
}

/** English msgid of a state, translated by the component at render time. */
export function certSyncStateLabel(state: CertSyncState): string {
  return STATE_LABELS[state] ?? state
}

export function certSyncStateTone(state: CertSyncState): CertSyncStateTone {
  return STATE_TONES[state] ?? 'default'
}

/**
 * Whether a certificate belongs to the selected node: it was issued for the
 * node, or the node is one of its explicit sync targets.
 */
export function certBelongsToNode(
  cert: Pick<Cert, 'delegated_node_id' | 'sync_node_ids'> | undefined,
  nodeId: number,
): boolean {
  if (!cert || !(nodeId > 0))
    return false

  if (cert.delegated_node_id === nodeId)
    return true

  return (cert.sync_node_ids ?? []).includes(nodeId)
}

/**
 * Whether the certificate detail page should ask for the sync status. Only a
 * standalone agent holds the files this controller pushes, and only for a
 * certificate that belongs to it.
 */
export function shouldShowCertSyncStatus(
  info: AgentInfo | undefined | null,
  cert: Pick<Cert, 'id' | 'delegated_node_id' | 'sync_node_ids'> | undefined,
  nodeId: number,
): boolean {
  return isStandaloneAgentInfo(info) && !!cert?.id && certBelongsToNode(cert, nodeId)
}

/**
 * State to show when the status request itself failed.
 *
 * The controller answers 502/503/504 when the node is unreachable; other
 * statuses (not implemented yet, authorization, server bug) are reported as
 * an error instead of pretending the node is offline.
 */
export function certSyncStateFromHttpStatus(httpStatus: number | undefined): CertSyncState | undefined {
  if (httpStatus === 502 || httpStatus === 503 || httpStatus === 504)
    return 'offline'

  return undefined
}

/** State shown by the card, preferring the body over a transport failure. */
export function certSyncDisplayState(
  status: CertSyncStatus | undefined,
  httpStatus: number | undefined,
): CertSyncState | undefined {
  return status?.state ?? certSyncStateFromHttpStatus(httpStatus)
}

/** Records on the node the controller does not manage, as reported by the controller. */
export function certSyncUnmanagedCount(status: CertSyncStatus | undefined): number {
  return status?.unmanaged_count ?? 0
}
