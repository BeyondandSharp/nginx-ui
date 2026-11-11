// Package nodehttp serves the certificate write, read, export and delete HTTP
// API from the records owned by the cert-store-node module.
//
// GET /api/certs and GET /api/certs/:id are the read routes of the certificate
// record surface, POST /api/certs creates a record, POST /api/certs/:id
// modifies one, POST /api/certs/:id/download exports the certificate files and
// DELETE /api/certs/:id removes one record. They no longer read or write the
// controller certificate table or dispatch to the cert-store controller
// artifact: the selected node's module answers certs.list, certs.get,
// certs.create, certs.update, certs.export and certs.delete, and the adapter
// package internal/modules/certstore/nodeapi maps the node records to the
// controller HTTP shape. The controller remains a pure reader and writer of the
// node records here.
//
// The write routes keep the validation of the old controller handlers: both ssl
// paths are required and must be absolute and distinct, challenge_method is
// http01 or dns01, key_type is parsed through helper.GetKeyType, and a supplied
// ssl_certificate/ssl_certificate_key pair must be complete and valid. The pair
// travels to the node as certificate_pem/key_pem and the node writes it only
// under the allowed roots (the nginx configuration root and its ssl directory),
// atomically and never into a path the caller did not bound. The response never
// echoes the supplied private key.
//
// The delete route passes the controller's nginx configuration root and its
// ssl directory as the allowed roots. The node deletes the record first and
// then removes only the recorded certificate and key files that stay under
// those roots; a self-signed auto-cert additionally loses the directory the two
// files share when it is strictly below a root. A path outside the roots is
// skipped with a reason, never deleted, and a missing file is fine.
//
// The download route binds the same format, formats and pfx_password body the
// controller handler accepted, reads the PEM certificate and private key
// through certs.export and rebuilds the crt, key, pfx and zip encodings with
// the certstore helpers, so the file names, content types and archive layout
// are unchanged. The response carries the private key by design for an
// authenticated caller, so it is marked sensitive for the audit middleware.
//
// # Node selection
//
// The selected node comes from nodescope.RuntimeNodeID. The local full core
// (and a full peer) uses the local module host with a nil node and client, so
// the action runs against the local node database (node key 0). A runtime node
// loads its model.Node row and creates the agent client before the action is
// dispatched. A runtime node that the proxy middleware already refused never
// reaches these handlers.
//
// # Material policy
//
// certs.list, certs.get, certs.create and certs.update never carry certificate
// material. For the local full core the handler builds a model.Cert from the
// node record and runs certstore.Transformer, so certificate_info,
// deployment_status, used_by and the file-backed ssl_certificate/
// ssl_certificate_key fields keep the shape the old handlers produced. A runtime
// node cannot read the controller filesystem, so it answers the model.Cert
// fields only and never opens a certificate file. A read-only service token
// receives the same redacted private key the old detail handler returned.
//
// # Replica sync
//
// After a local full core write the handler attempts the transitional replica
// sync the old add/modify handlers performed: cert.SyncToRemoteServer pushes the
// written files to the sync nodes of the record and to the nodes of the sites
// and streams that load it. The attempt is best-effort, so a failure is logged
// and notified but never fails the write. A runtime node answers record fields
// only and does not sync here; cross-node replication for a runtime-node write
// stays transitional until the root ownership migration.
//
// # Renewal
//
// The certificate renewal cron still enumerates controller certificate rows.
// A record created or modified through these routes exists only on the node and
// is not auto-renewed until the renewal migration lands; these handlers do not
// write a controller row to bridge that gap.
//
// # Failure policy
//
// There is deliberately no controller artifact or table fallback.
//
//   - A missing record answers 404.
//   - An unusable integer id answers 400.
//   - A module activation, seed or action failure answers 409 with the
//     cert-store-node module name, mirroring the nginx-management dispatch.
//   - A node answer that cannot be decoded answers 500. nodeapi has no typed
//     decode error, so the handler recognises the "decode certificate" and
//     "map certificate" prefixes the adapter adds; every other adapter error is
//     a node-side availability failure and answers 409. This keeps a malformed
//     node answer distinguishable from an unavailable module without adding a
//     controller fallback.
package nodehttp
