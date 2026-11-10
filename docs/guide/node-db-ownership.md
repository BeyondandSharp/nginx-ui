# Node Database Ownership Contract

> Status: Phase 0 baseline, normative for Phases 1-5 of the
> [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md).
> The controller still owns the current tables; this page defines what moves,
> who owns it and what the controller is forbidden to touch. The frozen schema is
> in [Node Database Schema Snapshot (Phase 0)](./node-db-schema-snapshot.md), the
> recovery procedure in [Node Database Rollback Runbook](./node-db-rollback.md)
> and the day-two procedures in [Node Database Operations](./node-db-operations.md).

## Scope

This contract covers the node-local business data named by the plan: sites,
streams, snippets, access lists, upstream configs, site configs and certificate
records with their files and private keys. It also states which data stays on
the controller even though the records reference it.

The contract does not move controller-owned data. Users, sessions, tokens and
passkeys; nodes, credentials and namespaces; ingress policy; settings, audit,
license, notifications and AI; ACME accounts and DNS credentials; and
cross-node replication policy stay on the controller. The
[storage contract](./module-storage-contract.md) continues to govern how a
module exposes records through `store.v1`; the node database is the module's
private persistence and is not a controller database, a broker provider or a
second copy of one.

## Invariants

| ID | Invariant | Consequence |
| --- | --- | --- |
| C1 | A node owns node-local data and the database file that holds it | The records exist on the node that serves nginx; no other process is the authority |
| C2 | The controller never opens a node database | Every read and write reaches the node through a module action; a missing module means the feature is unavailable |
| C3 | There is no controller database fallback | After cutover, a disabled or absent node module disables the feature; it does not silently read the old tables |
| C4 | Migration never double-writes the same record | Read-only transition, then a single writer, then cleanup; one record has one writing process at a time |
| C5 | Cross-node references use UUIDs, never a node-local integer | A node-local `id` never leaves its database; the `uid` is the external identity |
| C6 | Certificate private keys never leave their owning node | The controller sees certificate metadata; material is read only by the owning node module through the secrets grant |
| C7 | One database file, one writer | The node database has a single writing process; readers tolerate WAL; no shared filesystem between nodes |
| C8 | Schema changes are additive and owned by the module that owns the data | A module runs its own versioned migrations; the controller runs no node-DB DDL |

## Node database location

Each node has exactly one database. The node key is the stable identity of the
node inside the controller: the decimal controller node id for a managed node,
and `0` for the local full core, matching the existing `IssueNodeID == 0`
convention.

| Node kind | Location | Opened by | Notes |
| --- | --- | --- | --- |
| Local full core (node key `0`) | `<data>/node-db/<node-key>/node.db` | The node-db layer in the full core | `<data>` is the core data directory that contains `app.ini` and `<database>.db` (default `/etc/nginx-ui`) |
| Headless node | `<module-data-root>/<node-key>/node.db` | The agent process | `<module-data-root>` is `NGINX_UI_MODULE_DATA_ROOT` (default `/etc/nginx-ui/module-data`), so the default is `/etc/nginx-ui/module-data/<node-key>/node.db` |
| Managed full peer | `<data>/node-db/<node-key>/node.db` on that peer | The node-db layer on that peer | The controller reaches it through that node's module API, never through a shared path |

Transitional exception: the `nginx-management-node` module (Phase 2) keeps the
relocated handler schema in `<node-key>/nginx-management.db` next to the
shard's `node.db`, because the two schemas cannot share one file before the
shard cutover. It follows the same ownership, permission and single-writer
rules, and the controller never opens it.

The directory is created `0700` and the database file `0600`; the file and its
backups are readable only by the node process and its operator. Phase 1 stores
the node key and the format version in `nodedb_meta(key, value)`
(`node_key` and `format_version='nodedb.v1'`) and refuses to open a database
whose recorded key differs from the expected key. The Phase 1 schema ledger is
`nodedb_migrations(module, version, name, checksum, applied_at)` with the
primary key `(module, version)`; each module owns its own namespace in that
ledger.

The node key is not a path to be guessed. The node-db layer treats it as an
opaque, non-empty, safe path element and persists it in
`nodedb_meta(key='node_key')` together with `format_version='nodedb.v1'`.
Opening a database whose stored key differs from the configured key returns
`ErrNodeKeyMismatch` and changes nothing, so a database restored under another
key must keep its original key (see
[Node Database Operations](./node-db-operations.md)); renaming the directory
alone does not change the key recorded in `nodedb_meta`, and Phase 1 has no
re-key command.

## Ownership matrix

The `Node DB table` column names the table that the module owns after the
phase that moves it. `Provider / action` names the module and the typed action
prefix from the plan; a `store.v1` collection is listed where one is or will be
registered, but the node database itself is not the storage broker.

| Data | Controller table today | Node DB table (phase) | Owner | Provider / action | External ID | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| sites | `sites` | `sites` (Phase 2) | Node | `nginx-management-node` / `sites.*`; collection `nginx-management/sites` | `uid` UUID | One record set per node; the file stays in the nginx configuration tree |
| streams | `streams` | `streams` (Phase 2) | Node | `nginx-management-node` / `streams.*`; collection `nginx-management/streams` | `uid` UUID | Same file/record split as sites |
| snippets | No table; rendered files | None (no table) | Node | `nginx-management-node` file actions | Path (no record id) | Snippets are file-backed today; see Decision D4 |
| access lists | `access_lists` | `access_lists` (Phase 2) | Node | `nginx-management-node` / `access_lists.*`; collection `nginx-management/access_lists` | `uid` UUID | `slug` remains the rendered file identity; `rules` stays a JSON column |
| upstream configs | `upstream_configs` | `upstream_configs` (Phase 2) | Node | `nginx-management-node` / `upstreams.*`; collection `nginx-management/upstreams` | `uid` UUID | `socket` stays unique per node |
| site configs (health checks) | `site_configs` | `site_configs` (Phase 2, not landed) | Node | `nginx-management-node` / site-config actions; no collection yet | `uid` UUID | Depends on a site in the same shard; the landed shard migrations v1-v4 do not create it yet |
| certificate records | `certs` | `certs` (Phase 3) | Node | `cert-store-node` / `certs.*`; collection `cert-store/certificates` | `uid` UUID | `resource` stays a secret encrypted at rest |
| certificate and private-key files | Files below the nginx certificate directory | `cert_files` metadata plus files (Phase 3, landed) | Node | `cert-store-node` | `cert_uid` + path | Private keys never leave the node; the table stores only metadata (kind, path, sha256, size) |
| ingress policy | `ingresses` | None | Controller | `nginx-management` adapter | `ingresses.external_id` | Generated sites are delivered to nodes; this record is not node data |
| namespaces | `namespaces` | None | Controller | nodes module | Adds `uid` in Phase 2 | Nodes receive a snapshot; sites and streams reference `namespace_uid` |
| ACME order, challenge, renewal and revocation state | None (in-process today) | Node tables in Phase 3 | Node execution | `acme-node` | `uid` UUID | Credentials are granted by the controller; the schema is fixed in Phase 3 |
| ACME accounts and keys | `acme_users` | None | Controller | `acme` | Adds `uid` in Phase 3 | Shared resource; the node receives a scoped capability |
| DNS credentials and domains | `dns_credentials`, `dns_domains` | None | Controller | `dns`, `acme` | Adds `uid` in Phase 3 | Certificates reference `dns_credential_uid` |
| Certificate inventory | None; runtime query | None | Controller runtime | aggregation | `uid` UUID | Never persisted on the controller |
| Certificate cross-node copy | None; in-process today | None | Controller orchestration | `certs.sync.plan` / `certs.sync.apply` | `uid` UUID | The target node executes; the controller records task status only (Phase 4) |
| Users, audit, settings, license | `users`, `auth_tokens`, `passkeys`, `bans`, audit trail, settings files, embedded asset | None | Controller | `users-base`, `audit`, `settings`, `license` | — | Control plane; out of scope for the node database |

### Controller-only data

| Data | Current home | Why it stays |
| --- | --- | --- |
| Nodes, credentials, pairing state | `nodes`, `node_credentials`, `node_controller_credentials` | The controller authenticates the node; the node cannot own its own registration |
| Ingress policy | `ingresses` | It is declarative intent for generated sites, not a node record |
| Namespaces and deployment policy | `namespaces` | A policy over nodes; the node receives the resulting snapshot |
| ACME accounts, DNS credentials | `acme_users`, `dns_credentials`, `dns_domains` | Shared credentials granted to nodes |
| Users, sessions, tokens, passkeys, bans | `users`, `auth_tokens`, `passkeys`, `bans` | Authentication resolves before any node module |
| Settings, audit, license, notifications, AI | Settings files, JSONL audit, embedded asset, module stores | Control-plane and operator state |
| Replication policy and task status | `sync_node_ids`, task records (Phase 4) | Cross-node policy; a single node must not decide it |

### File-backed data without a table

Snippets are the one item in the plan's ownership matrix that has never had a
controller table. The controller parses and renders them from the nginx
configuration tree (`internal/snippet`); their source of truth is already the
node's file tree. The node database therefore stores no snippet row. The node's
snippet files are node-owned and are not copied into the node database; a future
snippet *record* table would need its own Phase decision and a schema snapshot
update.

The certificate and private-key files are the other file-backed data. They are
owned by the node and referenced by path; their metadata may be denormalized in
`certs`, but the material itself is a file plus the encrypted `certs.resource`
column. Neither is copied into the controller database.

### Adjacent tables not frozen by Phase 0

The following tables are node-local in spirit but are not part of the Phase 0
snapshot: `site_health_alert_states`, `config_backups` and the log index
tables. Their owner is recorded here for completeness; their schema and phase
are decided with the module that moves them (Phase 2 or Phase 4), and they must
be added to the snapshot in the same change.

## External identity rules

Every record that a module action exposes gets an external identity. The
external identity is a UUID, stored in a `uid` column; the node-local integer
primary key remains internal to the node.

| Rule | Requirement |
| --- | --- |
| X1 | The column is `uid TEXT NOT NULL` with a unique index `idx_<table>_uid` on each node shard, and a unique index on a controller table that gains one |
| X2 | The value is an RFC 4122 UUID, lower-case and hyphenated. Version 4 is generated for a record created on the node; version 5 is the deterministic identity the legacy import derives from a controller id. The shard validators accept version 4 and version 5 and require the RFC variant; comparisons are case-insensitive and storage normalizes to lower case |
| X3 | A `uid` is assigned once when a record is created or imported, is never derived from the integer id or the file path, and is never reused after deletion |
| X4 | A replica of the same logical record on another node keeps the same `uid`; the node-local `id` differs per node |
| X5 | Module actions and the API expose `uid` only; a node-local integer id is not a public identifier and must not be accepted from the controller |
| X6 | A reference that can cross a shard is stored as a `<target>_uid TEXT` column with no SQL foreign key; a dangling reference is reported as not found, never resolved against the controller database |
| X7 | The legacy import derives a deterministic version 5 `uid` from a controller id instead of changing the controller table: `namespace:<id>`, `site:<id>`, `stream:<id>`, `access_list:<id>`, `upstream_config:<id>` and `cert:<id>` under one fixed namespace. Controller tables stay unchanged |
| X8 | The import maps every legacy integer reference to its `uid`, including references inside JSON columns such as `access_lists.rules[].ref_id`; the mapping is reported, not stored as a permanent column |

| Node relation | Node DB representation | Constraint |
| --- | --- | --- |
| `site_configs` -> `sites` | `site_configs.site_id` (node-local) | Same shard; the relation is logical today and stays logical |
| `access_lists.rules[].ref_id` -> `access_lists.id` | JSON integer, remapped on import | Same shard; no cross-node reference |
| `sites` -> namespace | `sites.namespace_uid TEXT` | Cross-shard, no foreign key; the controller adapter resolves the namespace |
| `streams` -> namespace | `streams.namespace_uid TEXT` | Cross-shard, no foreign key |
| `certs` -> DNS credential | `certs.dns_credential_uid TEXT` | Cross-shard, no foreign key |
| `certs` -> ACME account | `certs.acme_user_uid TEXT` | Cross-shard, no foreign key |
| `ingresses` -> certificate | `ingresses.cert_uid TEXT` | Cross-shard; the controller resolves the node that owns the certificate |

The current controller foreign keys `fk_sites_namespace`, `fk_streams_namespace`,
`fk_certs_dns_credential` and `fk_certs_acme_user` (see the
[snapshot](./node-db-schema-snapshot.md)) do not exist in a node shard: they
point at controller-owned tables. The node shard keeps the value as an external
key and the controller adapter resolves it.

## Field authority

A node shard stores the fields whose authority is the node; fields whose
authority is the controller or another shard are merged by the controller
adapter so the existing API response does not change.

| Field today | Authority after the move | Handling |
| --- | --- | --- |
| `sites.path`, `description`, `advanced`, `remote_enabled`, `managed_by` | Node | Stored in the node shard |
| `streams.path`, `advanced`, `remote_enabled` | Node | Stored in the node shard |
| `access_lists.name`, `slug`, `rules`, `fallback` | Node | Stored in the node shard |
| `upstream_configs.socket`, `enabled` | Node | Stored in the node shard |
| `site_configs.*` | Node | Stored in the node shard once the table lands; the current shard migrations v1-v4 do not create it |
| `certs.*` except the controller-only references | Node | Stored in the node shard, with `resource` encrypted |
| `sites.namespace_id`, `streams.namespace_id` | Controller | Replaced by `namespace_uid`; the adapter supplies the current namespace |
| `sites.sync_node_ids`, `streams.sync_node_ids`, `certs.sync_node_ids` | Controller | The landed shard stores the value as a JSON column for import reconciliation and selection; the controller remains the authority |
| `certs.issue_node_id` | Controller | Kept in the landed cert shard column for traceability; the controller aggregate remains the authority |
| `sites.dns_domain_id`, `dns_record_id`, `dns_record_name`, `dns_record_type`, `dns_record_exists`, `dns_records` | Controller DNS shard | Controller-merged; the adapter merge is not implemented yet and the landed shard keeps node-owned extras in its JSON `payload` column |
| `certs.dns_credential_id`, `certs.acme_user_id` | Controller | Not mapped to the node shard yet (known gap); the node record has no `dns_credential_uid`/`acme_user_uid` column |

The exact shard column set is fixed by the Phase 2 and Phase 3 migrations and is
then recorded in the snapshot page. Phase 0 fixes the rules, not the final
column list.

## What the controller must never open

| Prohibited | Why | Allowed alternative |
| --- | --- | --- |
| Opening `node.db` with GORM, `database/sql`, the sqlite CLI, or any driver from controller code | The controller would become a second writer and could read another node's keys | A node module action, executed by the module that owns the data |
| Running node-DB migrations, `PRAGMA`, `VACUUM`, `quick_check` or a backup from the controller process | Schema and integrity are the node's responsibility; a controller-side write breaks C7 | The node module's `db.migrate` action; the node-side tools in [Operations](./node-db-operations.md) |
| Mounting, copying or streaming a node database file between nodes | Cross-node filesystem sharing breaks the single-writer rule and the key boundary | An opaque backup archive produced and restored on the node; cross-node copy uses module tasks |
| Reading `certs.resource` or the sealer key material | Private keys stay on the node (C6) | Certificate metadata through `certs.*`; material only through a secrets-granted action on the owning node |
| Falling back to `sites`, `streams`, `access_lists`, `upstream_configs`, `site_configs` or `certs` when the module is absent | Reintroduces double writes and divergence (C3, C4) | Report the capability as unavailable; the page hides the feature |
| Parsing the node database schema in controller code | Couples the controller to a schema it does not own | Versioned module actions and the module's own API |
| Including node databases in the controller database backup job | Different keys, different manifests, different restore targets | Separate node-DB backup as described in [Operations](./node-db-operations.md) |

On a full core the same process hosts both roles, but the boundary is the same:
the node-db layer (the node role) owns the handle, and the controller API,
aggregation code and controller background jobs never hold it.

The only programs allowed to open a node database are the node process itself,
its node-db migration/backup tools running on that node, and an operator
inspecting a **copy** of the file with read-only tools. The controller is never
one of them.

## Provider responsibilities

| Module | Owns | Migrations | Must not |
| --- | --- | --- | --- |
| `nginx-management-node` | `sites`, `streams`, `access_lists`, `upstream_configs` in the node DB (landed, v1-v4); `site_configs` is pending; the nginx config and reload path | Module namespace `nginx-management`, additive, ordered | Read the controller database, join controller tables, or write certificate material |
| `cert-store-node` | `certificates` and `cert_files` in the node DB (landed, v1-v2); certificate and key files; import, delete, archive, download, issue, renew, revoke | Module namespace `cert-store`, additive, ordered | Export a private key without a secrets-granted, audited action; copy material to another node outside a sync task |

The landed shard schema is recorded in the
[snapshot](./node-db-schema-snapshot.md#landed-node-shard-schema): \
`nginx-management` v1-v4 (`sites`, `streams`, `access_lists`,
`upstream_configs`) and `cert-store` v1-v2 (`certificates`, `cert_files`).
The node record is the node-owned projection; controller-only fields such as the
DNS linkage and the ACME/DNS credential references are not part of it yet (see
the known gaps in the [migration plan](./node-db-migration-plan.md#known-gaps)).

Migrations are additive: a release may add a table, column or index and backfill
data, but must not drop or rename a column in the same release that introduces
the change. The last read-only controller version stays available for one
release as the rollback path (see
[Rollback](./node-db-rollback.md)).

## Relation to the storage contract

The [Module Storage Contract](./module-storage-contract.md) defines how a module
exposes records through the `store.v1` broker. Two different boundaries are in
play:

- the **node database** is the private persistence of a node module; it is not
  exposed to the controller and has no generic record API;
- `store.v1` is the module-facing contract used when a module needs to share a
  collection with another module; its database provider stores opaque documents
  in `storage_records` and is unrelated to the node database.

`nginx-management` is recorded as adapter-only under `store.v1` today: sites,
streams, upstreams, snippets and access lists are parsed from the nginx file
tree, so the module does not register a broker collection. That decision is
about the broker, not about ownership: the node database still becomes the
authority for the site, stream, access-list, upstream and site-config records
in Phase 2. If the module later needs to share one of those collections, it
registers a provider that reads its node database; the collection name is then
the one listed in the ownership matrix.

## Migration and import ownership

1. The controller exports legacy rows read-only; it does not write the node
   database and does not mark the controller tables read-only first.
2. The node module imports into its node database inside a transaction. Import
   is idempotent per `uid` and refuses a second import of the same record with
   different fields unless the caller forces it.
3. Owner assignment follows the plan: the local full core by default; a record
   with `SyncNodeIDs` is copied to each listed node and keeps the same `uid` on
   every copy. A record that is not selected for a node is not imported there.
4. Verification compares row counts, `uid` sets, per-table SHA-256 over a
   normalized dump and certificate file fingerprints before the controller
   tables are marked read-only.
5. Only after verification does the single-writer switch run; see
   [Rollback](./node-db-rollback.md) for the gates.

## Phase 0 decisions

| ID | Decision | Rationale |
| --- | --- | --- |
| D1 | Pure-Go SQLite (`modernc.org/sqlite`) is the node database engine | The node artifacts must stay CGO-free and small; SQLite fits the query and backup needs |
| D2 | One database file per node key, one writer | Simplest lock and backup story; it matches the one-node-one-data rule |
| D3 | External identity is a `uid` UUID column; integer ids stay node-local | Cross-node references must survive id changes and replicas |
| D4 | Snippets stay file-backed and have no node DB table | Their source of truth is already the node file tree; a table would add a second source |
| D5 | Cross-shard references are external keys without SQL foreign keys | SQLite cannot enforce a foreign key across two databases or nodes |
| D6 | The controller never opens a node database | Prevents double writes and protects private keys |
| D7 | Back up and test a restore before every schema change | A node database is the only copy of its records |
| D8 | No dual write outside the documented transition | Double writes are the top divergence risk in the plan |
| D9 | The node key is stable and checked on open; a restored database keeps its original key | Prevents a node from serving another node's data; Phase 1 refuses a mismatched key |

## Implementation checklist

| Item | Phase | Done when |
| --- | --- | --- |
| This contract reviewed and linked from the plan | 0 | The plan, snapshot, rollback and operations pages are published |
| Node database layer with migrations, transactions, backup and sealer | 1 | An empty node initializes and upgrades its database |
| `nginx-management-node` shard and controller adapter | 2 | Local and remote CRUD parity; removing the module hides the feature |
| `cert-store-node` shard, encryption and scoped credentials | 3 | Keys and files exist only on nodes |
| Replication and aggregation tasks | 4 | Repeating a sync task does not duplicate records |
| Controller tables read-only, then removed | 5 | Rollback drill completes in under 30 minutes |

## References

- [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md):
  the phases and the ownership matrix this page expands.
- [Node Database Schema Snapshot (Phase 0)](./node-db-schema-snapshot.md): the
  frozen columns, types, indexes and relations.
- [Node Database Rollback Runbook](./node-db-rollback.md): read-only transition,
  backup/restore and the 30-minute drill.
- [Node Database Operations](./node-db-operations.md): backup, restore, node
  replacement, permissions, key rotation and offline nodes.
- [Module Storage Contract](./module-storage-contract.md) and
  [Module Structure](./module-structure.md): the `store.v1` boundary and the
  module inventory.
- [Headless Core Node](./agent-node.md): the node build profile and its data
  directories.
- `model/site.go`, `model/stream.go`, `model/access_list.go`,
  `model/upstream_config.go`, `model/site_config.go`, `model/cert.go`: the
  current schema.
