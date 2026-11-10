// Package legacy implements the controller-side half of the node database
// migration: it reads legacy controller rows and builds a node-db-export/v1
// archive for one target node.
//
// The archive format, the deterministic external identity, the node-side import
// and the verification live in the archive subpackage. That split is deliberate:
// this package may import the controller model, GORM and settings, while the
// archive subpackage must stay free of GORM and the controller stack so the node
// action binary can link it and stay small and CGO-free.
//
// The exporter never writes the controller database. Both entry points open the
// controller SQLite file read-only and only run SELECT queries, as required by
// step 1 of the data migration in docs/guide/node-db-migration-plan.md section 6.
//
// # External identity
//
// Every exported record gets a deterministic RFC 4122 version 5 uid derived from
// the controller integer id with archive.DeriveUID (a fixed namespace constant
// and the stable key "<kind>:<id>", for example "site:42"). Re-running an export
// over the same rows produces the same uids, so an import is idempotent and a
// replica of a record keeps one uid on every node. The controller id stays in
// the archive record as legacy_id for traceability. A namespace reference is
// exported as archive.DeriveNamespaceUID(id); the namespace record itself stays
// on the controller.
//
// # Secrets
//
// Certificate material is exported only when ExportOptions.WithSecrets is set,
// which the CLI only allows together with a settings bootstrap that can decrypt
// the controller certificate resource. Without it the archive records the
// metadata-only secret policy and the resource column is not even selected.
package legacy
