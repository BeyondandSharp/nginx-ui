// Package archive defines the node-db-export/v1 archive format and the
// node-side import and verification of it.
//
// The archive is the migration vehicle from the controller database to the
// per-node database described in docs/guide/node-db-migration-plan.md section 6.
// The controller-side exporter in the parent package builds it from controller
// rows; this package is deliberately free of GORM, the controller models and
// settings, so the node action binary can link it while staying CGO-free and
// without the controller stack.
//
// # Format
//
// An archive is one JSON document with the format id "node-db-export/v1". It
// carries:
//
//   - metadata: the format id, the creation time, the source (application
//     version, controller database and target node key) and the export options,
//     including whether certificate material was included;
//   - the records grouped by shard: sites, streams, access_lists,
//     upstream_configs and certificates;
//   - namespace_uids: the deterministic mapping of the controller namespace
//     ids referenced by sites and streams. Namespaces themselves stay on the
//     controller;
//   - a manifest with the record count and a canonical aggregate hash per
//     table;
//   - a per-record SHA-256 over the canonical JSON encoding of the record.
//
// # External identity
//
// Every record keeps the controller integer id as its legacy_id for
// traceability, and gets a deterministic external uid derived from the
// controller id (see DeriveUID). Re-running an export over the same controller
// rows therefore produces identical uids, and importing the same archive twice
// is idempotent by uid. Namespace references use DeriveNamespaceUID, a
// deterministic uid over the controller namespace id, consistent with the
// external-identity rules in docs/guide/node-db-ownership.md.
//
// # Hashes
//
// The per-record SHA-256 covers the whole record payload, including the legacy
// id, the timestamps and, when present, the certificate material. The manifest
// aggregate hash covers the node-owned projection of each record, using the
// same algorithm as the node shards, so a verification can recompute it from
// the target database. Certificate file fingerprints are not part of the
// manifest; they are checked against the node filesystem by Verify.
//
// # Secrets
//
// Certificate material is included only when the operator asked for it
// explicitly. An archive that carries no material records the metadata-only
// secret policy and Validate rejects one that contradicts its policy. The
// archive file itself is written with mode 0600 (see WriteFile), and no error
// or report of this package ever renders material bytes.
package archive
