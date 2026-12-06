import type { HTTPSRequest } from '@/api/https'

// Certificate ids of a DNS-01 run the main node performs for a node.
//
// The controller answers with two ids: `certificate_id` is the record in the
// controller certificate manager, `remote_certificate_id` is the record the
// node keeps the certificate in. The HTTPS onboarding endpoint that consumes
// the id is served by the controller for a standalone agent and by the node
// itself for the proxied full-instance path, so the id that makes sense
// depends on which side rewrites the site:
//
// - the local instance never delegates (it issues the certificate itself), so
//   the request is untouched;
// - a proxied full instance looks the record up in its own certificate store,
//   so it needs `remote_certificate_id` (the historical behaviour);
// - a standalone agent runs the onboarding on the controller, where only the
//   controller record exists, so it needs `certificate_id`.
//
// `remote_certificate_id` is also the proof that the node received the
// certificate; when it is missing the run cannot succeed on either side.

/** A delegated issuance stream message, reduced to the fields this fix needs. */
export interface DelegatedCertificateMessage {
  certificate_id?: number
  remote_certificate_id?: number
}

/** Why the certificate id of a delegated issuance cannot be used. */
export type DelegatedCertificateError = 'controller-id-missing' | 'node-confirmation-missing'

export type IssuedCertificateResult
  = | { request: HTTPSRequest }
    | { error: DelegatedCertificateError }

/**
 * Returns the onboarding request with the certificate id to carry on.
 *
 * `delegated` is the final message of the issuance stream, or `undefined` when
 * the run does not delegate any issuance. `controllerServed` says whether the
 * onboarding endpoint runs on the controller (a standalone agent) instead of
 * being proxied to the node.
 */
export function withIssuedCertificate(
  request: HTTPSRequest,
  delegated: DelegatedCertificateMessage | undefined,
  controllerServed: boolean,
): IssuedCertificateResult {
  if (!delegated)
    return { request }

  const controllerId = delegated.certificate_id ?? 0
  const remoteId = delegated.remote_certificate_id ?? 0

  // Without the node's confirmation the certificate is not installed there.
  if (!remoteId)
    return { error: 'node-confirmation-missing' }

  const certificateId = controllerServed
    ? controllerId
    : remoteId

  if (!certificateId)
    return { error: 'controller-id-missing' }

  return {
    request: {
      ...request,
      certificate_id: certificateId,
    },
  }
}
