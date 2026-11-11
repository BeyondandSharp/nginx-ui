// Package certnode is the node-side bootstrap of the certificate store module.
// It opens the per-node database, applies the certificate shard migrations and
// serves the certificate record, material, renewal-planning and ACME renewal
// actions that cmd/nginx-cert-store-node-module exposes over the node action
// protocol.
//
// # Node database
//
// The database lives at <NGINX_UI_NODE_DB_ROOT>/<node_key>/node.db, where the
// node key is the decimal controller node id or "0" for the local full core.
// Open uses internal/nodedb, so the parent directory is created with mode 0700,
// the file with mode 0600, WAL and a bounded busy timeout are enabled, and the
// node key and the format version are validated against nodedb_meta. The
// certificate tables are owned by internal/nodedb/certshard (module
// "cert-store", versions v1 certificates and v2 cert_files); Open registers
// those migrations and applies them, and Status reports the resulting schema
// versions.
//
// # Secrets
//
// Certificate material (private key, certificate, issuer certificate and CSR)
// is sealed with the node database Sealer. The sealer key comes from
// NGINX_UI_NODE_DB_KEY (32 raw bytes or its base64 encoding) or from the
// sealer_key action parameter; a database opened without a sealer rejects a
// material write with certshard.ErrNoSealer instead of storing plaintext. The
// package never logs material, and no record returned by List, Get, Status or
// the storage provider carries it. Material is read only through the explicit
// Store.GetMaterial call so an audit trail can be attached later. The renewal
// error path is scoped to file and ACME errors and never includes key bytes.
//
// # Identity
//
// A node record is addressed by its RFC 4122 uid, which is the external and
// cross-node identity. The transitional integer legacy_id is the controller
// certificate row id; it is stored as payload.legacy_id (a JSON integer) so
// the controller and the current HTTP surface can resolve node + legacy_id to
// uid while no frontend change is required. certs.seed accepts the id at the
// top level or in the payload, certs.get and certs.list accept it as a filter,
// and both return it next to the uid. A legacy id is scoped to one node and
// must never be used as a cross-node reference.
//
// # Renewal
//
// renewal.plan reports due certificates from the files recorded on the node.
// renewal.run performs one ACME renewal with lego v5: the controller passes a
// per-call capability with the ACME account key, registration, CA directory,
// proxy and challenge settings; the module rebuilds the lego certificate
// resource from the sealed material, renews it, writes the certificate and
// private key atomically to the recorded paths, re-seals the material and
// updates the record fingerprint, expiry and status. The capability is never
// persisted and no material is returned by any action.
//
// # Scope
//
// The package imports the standard library, internal/nodedb,
// internal/nodedb/certshard, internal/pathutil and lego. It never imports GORM,
// the controller model packages or Gin, so the certificate node artifact stays
// CGO-free. Controller-side seeding lives in
// internal/modules/certstore/nodeseed.
//
// # Delete cleanup
//
// certs.delete removes the record first and, when delete_files and
// allowed_roots are given, only the recorded certificate and private-key files
// that stay under one of the roots. A self-signed auto-cert also loses the
// directory its two files share when that directory is strictly below a root.
// The containment check uses internal/pathutil, the dependency-free helper the
// controller's helper.IsUnderDirectory wraps. An out-of-root path is reported
// in the result as skipped with a reason, never deleted.
package certnode
