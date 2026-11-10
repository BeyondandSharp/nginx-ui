// Package nodeserver runs the nginx-management record and file handlers in a
// node process whose database is the per-node database, and exposes them over
// the node action protocol.
//
// The package is deliberately a relocation, not a rewrite. The handler
// packages (sites, streams, snippets, access lists, configuration, templates
// and managed upstreams) keep their business logic; the node bootstrap only
// rebuilds the process state they read. It reuses moduleapi.Bootstrap, the
// shared artifact bootstrap, so the controller artifact and the node module
// mount the same route tables in the same order.
//
// # Node database
//
// The database lives at <NGINX_UI_NODE_DB_ROOT>/<node_key>/nginx-management.db.
// The node
// key is the decimal controller node id, or "0" for the local full core. Open
// creates the node key directory with mode 0700 and the database file with mode
// 0600, then opens it with WAL, a ten second busy timeout and foreign keys off,
// matching the controller schema. The module records the node key and the
// module schema version in nginx_management_node_meta; opening a database that
// belongs to another node key fails instead of adopting it.
//
// The schema is applied with GORM AutoMigrate over the node-owned models:
// namespaces (read-only snapshot), sites, streams, access lists, upstream
// configs, site configs and certificate metadata, plus the configuration
// deployment record and the configuration edit history the relocated
// configuration editor reads. Controller-only tables (users, nodes,
// llm_sessions, acme_users, dns_credentials) are never created.
//
// # Read-only snapshots
//
// Namespaces are a snapshot of controller policy: the node stores the fields a
// handler needs to resolve a namespace, and the node has no namespace mutation
// route. Certificate rows are a metadata-only snapshot: db.seed accepts the
// non-secret fields and never writes the certificate resource, private key,
// certificate or issuer certificate. The resource column stays NULL on the
// node, so seeding metadata can never overwrite material an issuance wrote
// there.
//
// # Routes
//
// The node engine mounts the site, stream, snippet, access-list, configuration,
// template and managed-upstream routes. It does not mount ingress, certificate
// import, auto-cert enrollment or HTTPS onboarding, and it does not start the
// site-check service: those own certificate material or controller policy and
// stay controller-side in this phase.
//
// # Transitional note
//
// Phase 2 of docs/guide/node-db-migration-plan.md also introduces a pure-Go
// node shard (internal/nodedb/nginxshard) with its own versioned migrations in
// <NGINX_UI_NODE_DB_ROOT>/<node_key>/node.db. This bootstrap predates the
// switch of the relocated handlers to that shard; the two schemas cannot share
// one file, so the relocated handlers keep their own database file
// (nginx-management.db) next to the shard database (node.db) for the same node
// key. The switch of the handlers to the shard is a later phase of the
// migration and is reported as a known gap; until then the node-db CLI and the
// shard tooling never open the handler database and vice versa.
package nodeserver
