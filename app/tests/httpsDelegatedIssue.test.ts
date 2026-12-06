import type { HTTPSRequest } from '@/api/https'
import { describe, expect, test } from 'bun:test'
import { withIssuedCertificate } from '@/views/site/site_edit/components/HTTPS/delegatedIssue'

function request(): HTTPSRequest {
  return {
    domains: ['app.example.com'],
    challenge_method: 'dns01',
    dns_credential_id: 3,
    redirect_http_to_https: true,
    key_type: 'P256',
    acme_user_id: 0,
    profile: '',
    must_staple: false,
    enable_common_name: false,
    revoke_old: false,
  }
}

describe('withIssuedCertificate', () => {
  test('the local instance delegates nothing and keeps the request untouched', () => {
    const original = request()
    const result = withIssuedCertificate(original, undefined, false)

    expect('error' in result).toBe(false)
    if ('request' in result) {
      // Same object: no certificate id is added for an issuance the node does
      // itself.
      expect(result.request).toBe(original)
      expect(result.request.certificate_id).toBeUndefined()
    }
  })

  test('a proxied full instance carries the record the node keeps', () => {
    // The node-side onboarding loads the certificate from the node database,
    // so the remote record is the one it understands (historical behaviour).
    const result = withIssuedCertificate(
      request(),
      { certificate_id: 501, remote_certificate_id: 77 },
      false,
    )

    expect('request' in result && result.request.certificate_id).toBe(77)
  })

  test('a standalone agent carries the controller record', () => {
    // The controller serves the onboarding locally and loads the certificate
    // from its own certificate manager, so the node record must not leak in.
    const result = withIssuedCertificate(
      request(),
      { certificate_id: 501, remote_certificate_id: 77 },
      true,
    )

    expect('request' in result && result.request.certificate_id).toBe(501)
  })

  test('a standalone agent reports a missing controller record', () => {
    // An older controller that only returns the node record cannot serve the
    // local onboarding: the run would load a record that does not exist there.
    const result = withIssuedCertificate(request(), { remote_certificate_id: 77 }, true)

    expect(result).toEqual({ error: 'controller-id-missing' })
  })

  test('a node that did not confirm the certificate fails on both paths', () => {
    expect(withIssuedCertificate(request(), { certificate_id: 501 }, true)).toEqual({
      error: 'node-confirmation-missing',
    })
    expect(withIssuedCertificate(request(), { certificate_id: 501 }, false)).toEqual({
      error: 'node-confirmation-missing',
    })
    expect(withIssuedCertificate(request(), {}, true)).toEqual({
      error: 'node-confirmation-missing',
    })
  })

  test('the original request is not mutated', () => {
    const original = request()
    withIssuedCertificate(original, { certificate_id: 501, remote_certificate_id: 77 }, true)

    expect(original.certificate_id).toBeUndefined()
    // Every other field is kept as it was.
    expect(original.challenge_method).toBe('dns01')
    expect(original.dns_credential_id).toBe(3)
  })
})
