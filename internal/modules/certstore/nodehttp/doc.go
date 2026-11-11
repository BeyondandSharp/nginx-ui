// Package nodehttp serves the certificate read HTTP API from the records owned
// by the cert-store-node module.
//
// GET /api/certs and GET /api/certs/:id are the two read routes of the
// certificate record surface. They no longer read the controller certificate
// table or dispatch to the cert-store controller artifact: the selected node's
// module answers certs.list and certs.get, and the adapter package
// internal/modules/certstore/nodeapi maps the node records to the controller
// HTTP shape. The controller remains a pure reader here.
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
// certs.list and certs.get never carry certificate material. For the local
// full core the handler builds a model.Cert from the node record and runs
// certstore.Transformer, so certificate_info, deployment_status, used_by and
// the file-backed ssl_certificate/ssl_certificate_key fields keep the shape the
// old handlers produced. A runtime node cannot read the controller filesystem,
// so it answers the model.Cert fields only and never opens a certificate file.
// A read-only service token receives the same redacted private key the old
// detail handler returned.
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
