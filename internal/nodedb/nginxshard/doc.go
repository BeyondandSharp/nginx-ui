// Package nginxshard implements the node-owned persistence for the
// nginx-management module. A node owns the sites, streams, access lists and
// upstream configs that its nginx serves; this package stores those records in
// the node database described by package nodedb.
//
// # Ownership
//
// The package follows the node database ownership contract
// (docs/guide/node-db-ownership.md): every table has an internal INTEGER
// PRIMARY KEY that never leaves the node and a uid TEXT external identity that
// is an RFC 4122 UUID: version 4 for records the node generates, and version 5
// for the deterministic name-based identifiers the migration tool derives from
// controller row identities. CRUD and provider callers address a record by
// its uid only, and every write is guarded by an optimistic version column.
// Cross-shard references, such as a site's namespace and an access rule's
// referenced list, are stored as uid values without SQL foreign keys.
//
// # Tables
//
// The shard owns four tables:
//
//   - sites: path, namespace_uid, advanced, remote_enabled, managed_by and
//     sync_node_ids; description and any future non-queried fields live in a
//     JSON payload column.
//   - streams: path, namespace_uid, advanced, remote_enabled and
//     sync_node_ids; the remaining fields live in the JSON payload.
//   - access_lists: name, slug and fallback; the rules live in the JSON payload.
//   - upstream_configs: socket and enabled; the remaining fields live in the
//     JSON payload.
//
// Every table also has created_at and updated_at stored as UTC RFC 3339 text
// and a version column defaulting to one. The fields the API filters or sorts
// on are real columns; a payload column keeps the schema additive for the rest.
//
// # Snippets
//
// Snippets deliberately have no table here (Phase 0 decision D4). Their source
// of truth has always been the node's nginx configuration file tree, which
// internal/snippet parses and renders; the controller never kept a snippet row
// either. Adding a snippet record table would create a second source of truth
// and require its own phase decision plus a schema snapshot update, so this
// shard stays file-backed for snippets and exposes no snippet collection.
//
// # Migrations
//
// Migrations is the ordered, versioned SQL this shard owns in the
// "nginx-management" namespace. A node bootstrap registers it with
// nodedb.RegisterMigrations (or the Register helper) and applies it with
// DB.Migrate. The migrations are additive: they create the shard tables and
// their indexes and never alter another module's schema.
//
// # Import and verification
//
// Import copies legacy controller rows into the shard. It is idempotent per
// uid: a second import of unchanged records skips them, a changed record is
// updated and its local version is bumped by one, and a missing record is
// created with an explicit uid supplied by the caller. Legacy integer
// references, such as access_lists.rules[].ref_id, must be remapped to a uid by
// the caller before Import; the shard never stores a node-local integer
// reference. Verify reports row
// counts, a deterministic content hash per record and a per-table aggregate
// hash so the migration tool can diff two shards or a shard and an export.
//
// # Storage contract
//
// Provider exposes the shard through the storageapi.Provider contract on the
// nginx-management/sites, nginx-management/streams,
// nginx-management/access_lists and nginx-management/upstreams collections.
// Records are the same uid-addressed records, rendered as Data JSON; the shard
// has no secret columns, so Secrets is always empty. The provider rejects
// collections it does not own and, like the Store, is safe for concurrent use.
package nginxshard
