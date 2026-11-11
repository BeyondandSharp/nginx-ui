// Package certnode is the node-side bootstrap of the certificate store module.
// It opens the per-node database, applies the certificate shard migrations and
// serves the certificate record, material and renewal-planning actions that
// cmd/nginx-cert-store-node-module exposes over the node action protocol.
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
// Store.GetMaterial call so an audit trail can be attached later.
//
// # Scope
//
// The package imports the standard library, internal/nodedb and
// internal/nodedb/certshard only. It never imports GORM, the controller model
// packages or Gin, so the certificate node artifact stays CGO-free and small.
// Controller-side seeding lives in internal/modules/certstore/nodeseed.
package certnode
