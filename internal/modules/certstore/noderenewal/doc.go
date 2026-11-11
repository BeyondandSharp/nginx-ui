// Package noderenewal dispatches certificate renewal to the certificate node
// module (cert-store-node) on the node that owns the certificate.
//
// # Decision D1B
//
// ACME renewal executes where the certificate material lives. The controller
// keeps the due decision (ARI for short-lived certificates, otherwise the
// remaining-validity threshold), builds a scoped ACME/DNS capability for one
// certificate, and asks the owning node to run renewal.run. It never runs an
// ACME client itself, and it never falls back to the acme-node module when the
// certificate module or the seeded record is missing: the renewal fails with a
// clear error instead.
//
// Self-signed renewal is not part of this path; it stays in the controller
// (internal/cert.RenewSelfSignedCerts) because it needs no ACME account.
//
// # Capability
//
// BuildCapability renders the per-call credentials of one certificate from the
// controller configuration: the ACME account (email, CA directory, registration
// and decrypted account key), the DNS credential provider and environment, the
// challenge method and port, the preferred chain, must-staple, profile, bundle
// and key type. The capability exists only in the action parameter map. It is
// never persisted, never written to the certificate log and never included in a
// result.
//
// The cert-store-node module declares the action permission only, so the
// dispatch is not a sensitive module action and the module audit does not record
// it. That is deliberate: a sensitive action would also require the secrets
// permission and would break the already-installed module manifests on every
// agent until they are reinstalled. The credential-bearing renewal is still
// auditable through the certificate log and the persisted renewal
// notifications, and the capability never leaves memory.
//
// # Ownership and seeding
//
// A certificate belongs to the node in issue_node_id, or to the local full core
// (node key 0). The dispatcher first activates the module on that node through
// nodemodule.Ensure, so the local full core installs the bundled module and a
// runtime node receives it through the agent; an unavailable artifact is a
// clear failure. Before dispatch the record is probed with certs.get and seeded
// with certs.seed only when the node does not have it. The local node may
// receive the certificate material because renewal resumes an existing
// certificate; a runtime node receives metadata only, because the controller
// never sends a private key to another host.
//
// # Material sealing
//
// The existing certificate material is what an ACME renewal resumes. The local
// node seals it with the controller-scoped key derived by
// nodeseed.SealerKey (passed as the optional sealer_key action parameter), so
// the seed and a later renewal agree on the same key. A runtime node keeps its
// own node database key; the controller never sends the derived key to it.
//
// # Transitional controller row
//
// The node module writes the new material, files and node record status. The
// controller only updates its transitional read-model certificate row (status,
// last attempt, last error) after the action returns, and keeps its
// notifications and certificate log.
package noderenewal
