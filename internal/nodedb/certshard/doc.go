// Package certshard implements the node-owned certificate store shard.
//
// The shard owns the "cert-store" migration namespace and the certificates and
// cert_files tables of a node database. Certificate records keep their
// node-local integer primary key internally and expose a UUID "uid" as the
// external identity, so a replica of the same logical record keeps its uid on
// another node while the integer id differs per node. A uid is an RFC 4122
// UUID: NewUID produces version 4 and NormalizeUID also accepts a deterministic
// version 5 uid from a migration tool. Other versions and variants are
// rejected.
//
// Certificate material (private key, certificate, issuer certificate and CSR)
// is never stored in plaintext and is never part of a record returned by Get or
// List. It is sealed with the node database Sealer into certificates.sealed_material
// and is read only through Store.GetMaterial, an explicit call so an audit
// trail can be attached later. A database opened without a Sealer answers
// ErrNoSealer instead of writing or returning plaintext.
//
// The package imports only the standard library, internal/nodedb and
// internal/storageapi. It never imports GORM, the controller model packages or
// Gin, so the node runtime stays free of the controller stack. Certificate file
// paths are stored as opaque strings and are never opened by this package.
package certshard
