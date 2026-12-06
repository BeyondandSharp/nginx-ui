import type { AgentInfo } from '@/api/agent'
import type { Cert, CertRenewalMethod } from '@/api/cert'
import { certRenewalMethodLabel } from './certState'

/**
 * Shared decisions for certificate pages while a standalone agent is the
 * selected node.
 *
 * A standalone agent has no certificate database and runs no ACME client: the
 * controller issues, renews and stores the certificate and only pushes the
 * files to the node through cert_sync. Pages therefore need to tell it apart
 * from a full Nginx UI instance and from a legacy agent (protocol 1), whose
 * certificate pages are still served by the node itself.
 */

/** Wire protocol of a standalone lightweight agent. */
export const STANDALONE_AGENT_PROTOCOL = 2

export type CertChallengeMethod = 'http01' | 'dns01'
export type CertVerifyOn = 'main' | 'node'

/** Whether the info response describes a standalone agent (protocol 2). */
export function isStandaloneAgentInfo(info: AgentInfo | undefined | null): boolean {
  return info?.agent_mode === true && (info.agent_protocol ?? 0) >= STANDALONE_AGENT_PROTOCOL
}

/**
 * Scope parameter of the certificate list for the selected node. Only the
 * list page asks for it; every other caller keeps the full list, so the
 * controller default stays unchanged.
 */
export function certListScope(isStandaloneAgent: boolean, showAll: boolean): 'node' | undefined {
  return isStandaloneAgent && !showAll
    ? 'node'
    : undefined
}

/**
 * HTTP-01 runs the ACME challenge on the node itself, which a standalone
 * agent cannot do. It stays available on a full instance and a legacy agent.
 */
export function isHttp01Available(isStandaloneAgent: boolean): boolean {
  return !isStandaloneAgent
}

/**
 * Challenge method to use on the selected node. A standalone agent can only
 * issue through the controller with DNS-01; IP certificates require HTTP-01,
 * which the caller reports separately.
 */
export function challengeMethodForNode(
  method: CertChallengeMethod,
  isStandaloneAgent: boolean,
  isIpOnly = false,
): CertChallengeMethod {
  if (!isStandaloneAgent || isIpOnly)
    return method

  return 'dns01'
}

/**
 * Where DNS-01 runs. A standalone agent cannot validate anything itself, so
 * the controller always does it and sends the certificate to the node.
 */
export function verifyOnForNode(verifyOn: CertVerifyOn | undefined, isStandaloneAgent: boolean): CertVerifyOn {
  return isStandaloneAgent
    ? 'main'
    : (verifyOn ?? 'main')
}

/**
 * Whether the certificate reaches the node through this instance.
 *
 * A standalone agent has no certificate store and no ACME client: the
 * certificate only exists on the node because this instance issues it there
 * (delegated issuance) or pushes the copy it keeps to the node (sync target).
 */
export function isCertSyncedToNode(
  cert: Pick<Cert, 'sync_node_ids' | 'delegated_node_id'> | undefined,
  nodeId: number,
): boolean {
  if (!cert || !(nodeId > 0))
    return false

  if ((cert.sync_node_ids ?? []).includes(nodeId))
    return true

  // A certificate issued for the node is delivered to it by the delegated
  // issuance flow instead of its sync targets.
  return cert.delegated_node_id === nodeId
}

/** How the list names the renewal of a certificate on the selected node. */
export type CertNodeRenewalDisplay = 'synced' | 'local'

/**
 * Renewal method shown in the list while a standalone agent is selected.
 *
 * The node-scoped list is authoritative: the backend only returns the
 * certificates this instance manages for the node (sync targets, delegated
 * issuance and certificates referenced by a synchronized site or stream), so
 * every row is delivered by this instance. Only the full list ("show all
 * certificates") can mix in certificates of other nodes, which keep their own
 * renewal method because this instance does not deliver them here.
 */
export function certListRenewalDisplay(
  isStandaloneAgent: boolean,
  cert: Pick<Cert, 'sync_node_ids' | 'delegated_node_id'> | undefined,
  nodeId: number,
  scope: 'node' | undefined,
): CertNodeRenewalDisplay {
  if (!isStandaloneAgent)
    return 'local'

  if (scope === 'node')
    return 'synced'

  return isCertSyncedToNode(cert, nodeId)
    ? 'synced'
    : 'local'
}

/**
 * Renewal method shown in the list. A certificate delivered by this instance
 * is labelled after the delivery instead of its own ACME settings, which the
 * node never runs.
 */
export function certRenewalDisplayLabel(
  display: CertNodeRenewalDisplay,
  method?: CertRenewalMethod,
  provider?: string,
): string {
  if (display === 'synced')
    return $gettext('Synced from this instance')

  return certRenewalMethodLabel(method, provider)
}

/** Issuance form the editor shows for a certificate. */
export type CertEditorManagement = 'acme' | 'self_signed' | 'none'

/**
 * Which issuance form the editor shows. A certificate delivered to the
 * selected standalone agent is issued and renewed by this instance, so both
 * the ACME settings and the self-signed parameters stay read-only there: the
 * page only reports the sync status.
 */
export function certEditorManagement(
  isAcme: boolean,
  isSelfSigned: boolean,
  hasSelfSignedPayload: boolean,
  showsSyncedCert: boolean,
): CertEditorManagement {
  if (showsSyncedCert)
    return 'none'

  if (isSelfSigned && hasSelfSignedPayload)
    return 'self_signed'

  return isAcme ? 'acme' : 'none'
}
