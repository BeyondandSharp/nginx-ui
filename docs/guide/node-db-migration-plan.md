# Per-Node Database and Node-Owned Module Migration Plan

## 1. Goal

Move node-local business data out of the controller SQLite database into a
database owned by each node, and expose it through node modules. The controller
keeps only the cluster control plane, shared credentials, and cross-node
aggregation.

In scope:

- `nginx-management`: sites, streams, snippets, access lists, upstream configs.
- `cert-store`: certificate records, certificate/private-key files, issuance,
  renewal and revocation state.
- Foundation: a versioned per-node database and migration framework.

Out of scope (stays on the controller):

- users/auth/tokens/passkeys;
- nodes, credentials and namespaces;
- ingress policy;
- settings, audit, license, notifications and AI;
- ACME accounts and DNS credentials;
- cross-node replication policy and UI aggregation.

## 2. Design Principles

1. The node owns node-local data and its database file.
2. The controller never opens a node database. It talks to node modules.
3. A missing module means the feature is unavailable; there is no controller
   database fallback.
4. Migration never double-writes the same row. Use read-only, then single
   writer, then cleanup.
5. Cross-node operations are explicit, idempotent tasks; there are no shared
   transactions across nodes.
6. Certificate private keys never leave their owning node.

## 3. Data Ownership Matrix

| Data | Owner | Notes |
| --- | --- | --- |
| sites | node DB | one record set per node |
| streams, snippets, access lists, upstream configs | node DB | local nginx configuration |
| ingress policy | controller | generated sites are delivered to nodes |
| namespaces | controller | deployment policy; nodes receive a snapshot |
| certificate records, files, private keys | node DB | one record set per node |
| ACME order/challenge/renewal/revocation | node execution | credentials are granted by the controller |
| ACME accounts, DNS credentials | controller | shared resources |
| certificate inventory | controller runtime query | not persisted in controller DB |
| certificate cross-node copy | controller orchestration | target node executes |
| users, audit, settings, license | controller | control plane |

## 4. Technical Design

### 4.1 node-db

Each node has one database:

- local full core: `<data>/node-db/<node-id>/node.db`
- remote agent: `<agent-data>/module-data/<node-id>/node.db`

Baseline: pure-Go SQLite (`modernc.org/sqlite`) so node artifacts stay
CGO-free. Evaluate bbolt only if artifact size or query needs make SQLite
impractical.

The database layer provides:

- connection and transaction helpers;
- schema version table and ordered migrations;
- backup/restore;
- per-module schema ownership;
- encrypted values for certificate private keys.

External IDs use UUIDs. Integer primary keys remain internal to one node. Cross
table references stay inside the same shard.

### 4.2 Module API

Node modules expose typed actions:

```text
db.migrate
sites.list / sites.get / sites.create / sites.update / sites.delete
streams.* / snippets.* / access_lists.* / upstreams.*
certs.list / certs.get / certs.import / certs.delete
certs.issue / certs.renew / certs.revoke
certs.sync.plan / certs.sync.apply
```

Controller adapters:

1. resolve the selected node;
2. ensure the node module;
3. forward the action and parameters;
4. aggregate results;
5. return 404/409 when the module is absent.

### 4.3 nginx-management-node

- Owns the node shard tables for sites, streams, snippets, access lists and
  upstream configs.
- Performs nginx config test/reload/restart through the existing control
  helpers.
- Uses the `files` module for transactional file writes.

Controller keeps namespaces, ingress policy, node selection and the aggregate
view. It does not persist node site rows.

### 4.4 cert-store-node

- Owns certificate records, files and private keys.
- Performs import, delete, archive, download, issuance, renewal and revocation.
- Receives a scoped ACME account/DNS credential capability from the controller.
- Accepts idempotent sync tasks from the controller.

Controller keeps ACME accounts, DNS credentials, the aggregate certificate
inventory, replication policy and audit. Certificate sync becomes:

1. controller reads source node record and files;
2. controller sends a task to the target node module;
3. target writes idempotently;
4. target confirms;
5. controller records task status only.

## 5. Phases

### Phase 0 - Baseline and decisions (0.5 week)

- freeze the current controller schema snapshot;
- confirm the node-db driver choice;
- document rollback;
- define the ownership matrix above as the implementation contract.

Exit: design review and migration script skeleton.

### Phase 1 - node-db foundation (1-2 weeks)

- implement `internal/nodedb`: open, migrations, transactions, backup;
- add data directory and permissions;
- add migration tests for fresh install, upgrade and rollback.

Exit: an empty node can initialize and upgrade its database.

### Phase 2 - nginx-management shard (2 weeks)

- add `nginx-management-node`;
- create node shard tables;
- switch controller adapters to node actions;
- keep namespaces/ingress policy on the controller;
- put controller tables into a read-only transition.

Exit: local and remote CRUD parity; module removal hides pages/API.

### Phase 3 - cert-store shard (2 weeks)

- add `cert-store-node`;
- create certificate record/file/key tables and encryption;
- implement import/delete/archive/download;
- implement issue/renew/revoke;
- grant scoped ACME account and DNS credential access;
- add controller aggregate inventory.

Exit: keys and certificate files exist only on nodes; the controller inventory
is a runtime aggregate.

### Phase 4 - replication and aggregation (1 week)

- replace certificate/site sync writes with task dispatch;
- add idempotency keys, retry and conflict policy;
- persist task status and audit;
- handle offline nodes and reconnect.

Exit: repeating a sync task does not duplicate records or files.

### Phase 5 - cutover and cleanup (1 week)

- switch all controller routes to node modules;
- remove the `cert-store` controller artifact (the `nginx-management` artifact
  is already retired);
- stop writing and then remove the migrated controller tables after one retained
  read-only version;
- update CI, docs, deployment scripts;
- run rollback drill.

Exit: full test suite passes; rollback to the previous artifacts completes in
under 30 minutes.

## 6. Data Migration

1. Export existing controller sites, streams, snippets, access lists, upstreams
   and certificate rows.
2. Group by owner: local full core by default; records with `SyncNodeIDs` are
   copied to their target nodes.
3. Import into each node shard.
4. Verify row counts, hashes and file fingerprints.
5. Mark controller tables read-only.
6. Switch the write path.
7. Remove old tables after one release cycle.

## 7. Test Strategy

- Unit: node-db migrations, transactions, encryption, module CRUD.
- Integration: local Docker controller plus the remote `192.168.2.30` node.
- Migration: old controller DB export to node shards, table-by-table diff.
- Failure: offline node, database lock, half-written file, key decrypt failure,
  interrupted replication.
- Concurrency: multiple node writers and controller aggregation reads.
- Security: unauthorized module action, private-key export audit, path
  traversal.
- UI: pages and buttons hidden when the module is absent.
- Full suite: `go test -tags=unembed -race -cover -count=1 ./...`.

## 8. Risks and Mitigations

| Risk | Mitigation |
| --- | --- |
| Double writes / divergence | read-only transition, single writer, verification |
| Cross-shard foreign keys | UUIDs and node-local references |
| Private key dispersion | encrypted node DB, backup/restore, key rotation |
| Certificate sync conflicts | explicit versions, idempotency keys, manual conflict resolution |
| Node database corruption | local backups, rebuild tool, read-only snapshots |
| Rollback impossible | keep old tables read-only for one version; image rollback |
| Artifact CGO or size | pure-Go SQLite first; measure artifact size |

## 9. Deliverables

- `internal/nodedb` and migration framework;
- `nginx-management-node` and `cert-store-node` artifacts;
- controller adapters and aggregate APIs;
- migration/verification/rollback tools;
- UI gating;
- tests and CI updates;
- operations documentation for backup, restore and node replacement.

## 10. Definition of Done

- node databases can be backed up and restored independently;
- sites and certificates no longer write the controller database;
- the controller stores only control-plane data and aggregates;
- missing modules remove the corresponding feature;
- local and remote node validation passes;
- the full test suite passes;
- rollback drill succeeds.

## 11. Implementation status

Phase 0 is complete. Its outputs are normative for the next phases and are
linked here so a reader starts from the contract, not from this plan alone.

| Phase 0 output | Page |
| --- | --- |
| Ownership matrix and external identity contract | [Node Database Ownership Contract](./node-db-ownership.md) |
| Frozen controller schema | [Node Database Schema Snapshot (Phase 0)](./node-db-schema-snapshot.md), canonical listing SHA-256 `e4bd7b607cec36eaf02854c25305fd82855b06fe1d78b482df52645068413f55` at commit `f50f7859ed769f5f5660c7b27a29a3051bbf579d` |
| Rollback design and 30-minute drill | [Node Database Rollback Runbook](./node-db-rollback.md) |
| Backup, restore, node replacement, permissions and key handling | [Node Database Operations](./node-db-operations.md) |

The Phase 0 decisions are recorded in the ownership contract: pure-Go SQLite
(`modernc.org/sqlite`), one database per node key with a single writer, a UUID
`uid` as the cross-node external identity, snippets staying file-backed, and
cross-shard references without SQL foreign keys. The controller schema of the
six migrated tables is frozen with the hash above; any later change must update
that page and the hash in the same change.

The implementation has landed in layers. The foundation, the two node shards,
the legacy export/import tooling and the first node module
(`nginx-management-node`) are in the tree. Runtime nodes and the local full
core both execute the nginx-management record and file surface on the node
through that module; the nginx-management controller artifact is retired, so a
missing module answers 409 instead of falling back to the controller tables. The
read-only transition of the controller tables, `site_configs` seeding and the
shard cutover are still open.

| Phase | Status | Evidence |
| --- | --- | --- |
| 0 Baseline and decisions | Done | The four Phase 0 pages are published; the driver, identity, snippet, backup and rollback decisions are recorded |
| 1 `internal/nodedb` foundation | Done | `internal/nodedb` provides the path layout (`CorePath`, `AgentPath`), open/metadata validation (`ErrNodeKeyMismatch`, `format_version=nodedb.v1`), the ordered per-module migration ledger (`nodedb_migrations`), writer transactions, `VACUUM INTO` backups with a manifest and AES-256-GCM sealing. Verified with a green `GOWORK=off go build ./...`, a CGO-free `CGO_ENABLED=0 go build ./internal/nodedb`, the race test suite and clean `go vet`/`gofmt`; an empty node can initialize and upgrade its database |
| 2 `nginx-management` shard | Partial | Landed: `internal/nodedb/nginxshard` owns module `nginx-management` with migrations v1-v4 (`sites`, `streams`, `access_lists`, `upstream_configs`), a store, a `storageapi.Provider`, and idempotent `Import`/`Verify`; `internal/nodedbshards` registers both shards. Also landed: the `nginx-management-node` node module (see below) with node-owned records and file writes for runtime nodes and the local full core, controller-side dispatch and seeding, site configs and health-alert state seeded to the node, and the rule that a missing module makes the feature unavailable (no controller artifact fallback). Pending: the read-only transition of the controller tables and their remaining core readers (ingress, cluster sync, site check), the certificate-coupled routes, and the move of the relocated handlers from their transitional GORM schema to `internal/nodedb/nginxshard` |
| 3 `cert-store` shard | Partial | Landed: `internal/nodedb/certshard` owns module `cert-store` with migrations v1 (`certificates`) and v2 (`cert_files`), AES-256-GCM `sealed_material`, a store, a provider, `Import`/`Verify` and `GetMaterial`/`SetMaterial`. Also landed: the `cert-store-node` node module (see below) with node-owned certificate records, files and sealed material, a controller seeder, read-only `renewal.plan`, and (decisions D1B/D2B) the ACME renewal engine itself: `renewal.run` executes on the node with a scoped capability, records keep the transitional integer `legacy_id`, and the controller is a configuration plane only (capability rendering, owning-node seeding, due decision and dispatch). Pending: the D3 material migration for runtime owners, the certificate HTTP route cutover, ARI inside the node plan, issuance, and node-to-node replication |
| 4 Replication and aggregation | Partial | Landed: the `node-db-export/v1` export/import/verify-import tooling (`internal/nodedb/legacy` and `legacy/archive`) with deterministic UUIDv5 identifiers and per-table manifest hashes. Pending: controller task dispatch, retry and offline-node handling |
| 5 Cutover and cleanup | Pending | Depends on Phases 2-4; includes the read-only window, controller table removal and the under-30-minute rollback drill |

### nginx-management node module (Phase 2, runtime nodes)

`nginx-management-node` runs the existing nginx-management record and file
handlers inside the node process instead of the controller. It is a
relocation, not a rewrite: `internal/modules/nginxmanagement/nodeserver` binds
the same handler packages to a node database
(`<NGINX_UI_NODE_DB_ROOT>/<node-key>/nginx-management.db`, directory `0700`,
file `0600`) and maps the node's `NGINX_*` environment into the settings the
handlers read. The module mounts sites, streams, snippets, access lists,
configuration, templates and managed upstreams and exposes them through the
node action protocol (`http`, `db.seed`, `db.status`, `db.reset`).

The controller routes the claimed nginx-management HTTP prefixes to that
module for both runtime nodes and the local full core, after installing it on
first use and seeding the node database from the controller records
(namespaces snapshot, sites and streams targeted at the node, access lists,
upstream configs, certificate metadata without material). The local node is
the controller host: its module database lives at
`<data>/module-data/0/nginx-management.db` and the seed copies every record.
Dispatched requests never write the controller database. A missing module means
the feature is unavailable: both the local full core and a runtime node answer
409 with the module name; neither the retired controller artifact nor the
controller tables are a fallback. Certificate issuance, import, ingress and the
stateful navigation reads stay controller-side.
Certificate issuance (`https`, `auto_cert`, certificate import), ingress and
every WebSocket route stay controller-side in this phase.

The module artifact is a static CGO-free binary of roughly 80 MB. The agent
rejects installs above its body limit (16 MiB by default), so a node that
installs it needs `max_body_bytes` raised (for example 128 MiB) in
`agent.ini`; the integration evidence for the paired remote node is recorded
in the [integration baseline](./node-db-integration-baseline.md).

### cert-store node module (Phase 3 start)

`cert-store-node` (`cmd/nginx-cert-store-node-module`) owns certificate
records, certificate/private-key files and sealed material on the node, using
`internal/nodedb` with the `cert-store` shard in
`<NGINX_UI_NODE_DB_ROOT>/<node-key>/node.db`. It serves `certs.seed`,
`certs.list`, `certs.get`, `certs.delete`, `certs.status` and
`renewal.plan` over the node action protocol. The renewal plan is read-only:
it reads the recorded certificate files, parses their expiry and reports the
records that are due (or why a file is missing), so the controller can decide
what to renew. The module never returns or logs material, and `certs.seed`
accepts the controller certificate material only when a node sealer is
configured, re-sealing it with the node key.

Controller-side seeding lives in `internal/modules/certstore/nodeseed`
(metadata by default, material only on request) and is not yet wired to the
certificate routes or the renewal cron: ACME accounts, DNS credentials and
issuance stay controller-side until a scoped capability is handed to a
node-executed renewal action. That wiring is the next step of Phase 3; the
target architecture, the decisions to close (where ACME renewal executes, how
the certificate `uid` maps to the public API id, how material moves once) and
the implementation sequence are in
[Certificate Store and Renewal Node Migration](./cert-store-node-migration.md).
The remaining certificate HTTP cutover and the core reader migration (ingress,
clustersync, sitecheck, certificate usage) are tracked in
[Remaining Node-Owned Reader Migration](./node-db-reader-migration.md). The
nginx-management controller artifact has been retired and the node module owns
that surface.

The controller binary ships the `nginx-ui node-db` CLI and
`cmd/nginx-nodedb-module` provides the static node action surface; the
[Operations guide](./node-db-operations.md) is the command reference. The
observed local Docker and remote-node evidence (init, migrate, status, backup,
verify and restore all exit 0; `cert-store: 2` and `nginx-management: 4`) is
recorded in the
[integration baseline](./node-db-integration-baseline.md).

### Known gaps

1. The module host exports `NGINX_UI_NODE_DB_ROOT` (the module data root) but
   not `NGINX_UI_NODE_KEY` or `NGINX_UI_NODE_DB_KEY`; `nginx-management-node`
   takes the node key per action, while `cmd/nginx-nodedb-module` still needs a
   wrapper that supplies both values until pairing delivers the node key.
2. There is no static node-side CLI. `nginx-ui node-db` is linked into the
   CGO/glibc controller and cannot run on an Alpine/musl node; use the static
   `nginx-nodedb-module` there, or build a static CLI.
3. Certificate controller timestamps are not preserved in the cert shard.
4. Local-only access lists and upstream configs are not transitively included
   for a remote node export; `--include-local` is the escape hatch.
5. Controller-only certificate references (`dns_credential_id`,
   `acme_user_id`) are not mapped to the node shard.
6. `--with-secrets` archives contain plaintext certificate key material in a
   `0600` file.
7. The nginx-management HTTP surface (local and runtime) is executed by
   `nginx-management-node`; a missing module answers 409 and there is no
   controller artifact fallback. The controller tables are no longer written by
   that surface, but core services (certificate renewal, ingress, cluster sync,
   site check) still read them; making that read-only and moving those readers
   is the next step of Phase 2.
8. The relocated handlers keep their transitional GORM schema in
   `nginx-management.db`, next to the Phase 2 shard database `node.db`; the
   move onto `internal/nodedb/nginxshard` at one file per node is still open.
9. Certificate-coupled routes (HTTPS onboarding, auto-cert enrolment,
   certificate import), ingress and WebSocket routes stay controller-side in
   this phase; `site_configs` and site-check health state are not seeded on the
   node.
10. The static node module artifact is roughly 80 MB, above the agent's
    16 MiB default request body limit; the operator must raise
    `max_body_bytes` (for example 128 MiB) for the module installation to
    succeed.
11. The certificate HTTP routes still run in the `cert-store` controller
    artifact. Runtime-owned certificate material is migrated lazily on the
    first renewal (D3): the controller probes `certs.material_status`, seeds
    the resource to the owner when missing and verifies the fingerprint before
    dispatching `renewal.run`. A certificate that is never renewed still has
    its material only in the controller, so the bulk migration is required
    before the route cutover. The controller still computes the due decision
    with `acme-node` `cert_info` (ARI) and keeps replica sync through the
    existing node export path until replication becomes a node-to-node task.
12. `renewal.run` and `certs.seed` dispatch with the module `action`
    permission, not `secrets`; the capability stays in memory, but a stronger
    audit grant is required before the certificate route cutover.
13. The local-node sealer key is derived from the controller crypto secret, so
    rotating that secret invalidates previously sealed local certificate
    material; the derivation and its rotation rules are documented in the
    seeder.
12. The site-navigation reads (`/api/site_navigation` and its status route)
    still come from the controller's in-memory site-check service, which reads
    the controller tables. Site configs and health-alert state are seeded to
    the node, but moving the site-check service itself (and the ingress apply
    queue and the cluster sync writers that still touch the controller site
    records) is the remaining Phase 2 work.

Verification commands for the phases that touch code:

```bash
GOWORK=off go build ./...
GOWORK=off go test -tags=unembed -race -count=1 ./internal/nodedb/... ./internal/cmd/...
```

Integration and documentation checks:

```bash
scripts/node-db/build-binaries.sh
scripts/node-db/node-db-smoke.sh --reset
scripts/node-db/remote-node-db-smoke.sh run --reset
bun run docs:build
```
