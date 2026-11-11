# Certificate Store and Renewal Node Migration (Design Baseline)

> Status: Phase 3 implementation in progress. The node module foundation has
> landed (certificate records, files, sealed material, `renewal.plan`). The
> decisions are closed: **D1B** (the ACME renewal engine executes inside
> `cert-store-node`) and **D2B** (transitional per-node integer ids). The
> controller is a configuration plane only: it provisions nodes, seeds their
> records, renders scoped capabilities and orchestrates; it does not execute
> certificate capabilities itself. This page records the target architecture,
> the decisions, and the implementation sequence. It complements the
> [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md)
> and the [Certificate Renewal on Nodes](./certificate-node-renewal.md) guide.

## Current state

| Layer | State |
| --- | --- |
| Node module | `cert-store-node` (`cmd/nginx-cert-store-node-module`) over `internal/nodedb` + `certshard`: `certs.seed/list/get/delete/status`, read-only `renewal.plan`; material sealed with the node Sealer |
| Controller seeder | `internal/modules/certstore/nodeseed`: metadata by default, material only on request; idempotent, never writes the controller database |
| Controller routes | the certificate record and file surface runs on `cert-store-node` through explicit core routes; the `cert-store` controller artifact serves only the auxiliary recommendation, discover and parse-archive routes |
| Renewal | the controller cron (`internal/cron/auto_cert.go` → `cert.AutoCert`) decides with ARI/threshold and either renews locally or dispatches to `acme-node` on the node |
| Controller data | `certs`, `certs.resource` (private key material), certificate files on the controller host |

## Target ownership

- The node owns the certificate records, the certificate/private-key files and
  the encrypted material; the node database is the only persistent copy.
- The controller keeps ACME accounts, DNS credentials, replication policy,
  audit, the aggregate inventory (runtime query) and node selection.
- The controller never opens a node database and never persists private keys.
- Renewal runs on the owning node. The controller sends an idempotent renewal
  task with a scoped ACME account/DNS credential capability and records the
  task status and audit entries.

## Decisions required before the cutover

### D1. Where does ACME renewal execute? (decided: B)

The current node path is already key-safe: `internal/cert/node_issue.go` asks
`acme-node` for the certificate validity window, decides ARI/threshold in the
controller, and dispatches the renewal to `acme-node` on the node; the private
key never leaves the node. A local (controller-owned) certificate is renewed in
the controller process, which is the local node.

- **Option A (recommended): keep execution where the material lives and move
  the state to the certificate module.** `cert-store-node` owns the record,
  files and material plus the renewal state (auto-cert flag, status, last
  error/attempt, schedule fingerprint, ARI cache). The controller cron asks
  each node's certificate module for due records and dispatches the renewal to
  the same execution path used today (node `acme-node` for runtime nodes, the
  local engine for the local node), then writes the resulting status and
  refreshed metadata back through the module. No key leaves the node and no
  new ACME client is needed.
- **Option B: move the whole renewal engine into `cert-store-node`.** The
  module would link `lego`, request a scoped ACME account/DNS credential per
  task and renew itself. Cleaner ownership, but duplicates the `acme-node`
  engine and needs a capability handshake; larger and riskier.
- **Option C: controller renews with material write-back.** The controller
  reads `certs.material` and writes the new material back. Violates the
  invariant; reject unless an audited exception is explicit.

Option A is the smallest conformant step: it moves the renewal state and
decisioning to the certificate module while keeping the existing key-safe
execution path.

### D2. External identity and the UI (decided: B)

Node certificate records use a UUID `uid`. The current certificate API uses
the controller integer `id` in paths (`/api/certs/:id` for download, modify,
delete, revoke). Two options:

- **Option A: expose `uid` as the certificate id** in the API and UI for every
  node, and keep the controller's legacy integer id in the seed payload
  (`payload.legacy_id`) for one release. Conformant, but requires a frontend
  change (`:id` to `:uid`) and a controller mapping for the legacy import.
- **Option B (recommended): transitional per-node integer ids.** The node
  record keeps the legacy integer id in its payload; the certificate API keeps
  the current integer path ids, scoped by the selected node (the UI always
  sends `X-Node-ID` for a runtime node), and the controller resolves
  `node + legacy_id` to the node record `uid`. Cross-node aggregation and the
  new inventory use `uid` only. No frontend change is required in this phase;
  the API can switch to `uid` later once the UI supports node-scoped ids.
- **Option C: node-local integers as the real external ids.** Cheapest for the
  local node but keeps node-local integers as external identifiers, which the
  ownership contract forbids for cross-node references; reject.

### D3. One-time material migration

Existing controller certificate material must move to the owning node exactly
once:

1. the controller decrypts the row in memory (it already holds the key today);
2. it sends `certs.seed` with `material` to the owning node (local node key 0
   or the node recorded in `issue_node_id`/`sync_node_ids`);
3. the node seals the material with its own key and reports counts;
4. a verification action compares fingerprints;
5. the controller removes the material columns (or drops the table) only after
   verification and a retained read-only window.

The material transfer must be audited (who, when, which certificates) without
logging key bytes.

### D4. Write cutover and rollback

- Single writer: the node module writes; the controller keeps a read-only
  aggregate view.
- The certificate store HTTP routes move to the node module (local and runtime)
  with a strict 409 when the module is absent, mirroring the nginx-management
  dispatch (no controller artifact fallback).
- Issuance/import/enrolment routes keep their controller orchestration until
  the capability handshake exists, but they write through the node module.
- Rollback: keep the controller certificate table read-only for one release,
  back up the node databases before the cutover, and restore the previous
  artifacts if the migration fails.

## Controller as a configuration plane

The controller is only the configuration and orchestration plane. It renders
node configuration (ACME account, DNS credential, renewal policy), seeds the
node-owned records, decides when a certificate is due, dispatches the
idempotent tasks and keeps audit/notifications. The node modules execute:
`cert-store-node` runs the ACME renewal engine with the scoped capability it
receives for one task, writes the files on the node and stores the sealed
material; no controller process performs an ACME operation.

## Implementation status

Landed on the current branch:

- **D2B identity**: the node certificate record keeps `legacy_id` = controller
  certificate id in its payload; `certs.seed` accepts it, `certs.get/list`
  resolve and return it, and the `uid` remains the external id. The scan is
  in-memory in the module; a real column is a later storage optimisation.
- **Certificate reads and delete on the node**: `GET /api/certs`,
  `GET /api/certs/:id`, `POST /api/certs/:id/download` and
  `DELETE /api/certs/:id` are served from the node module through
  `internal/modules/certstore/nodeapi` and `nodehttp`; the local node keeps the
  old response shape via `certstore.Transformer`, and a missing module answers
  409 instead of falling back to the controller artifact. Download uses
  `certs.export` (recorded files only, PEM validation, sensitive audit
  marking); delete uses `certs.delete` with bounded file cleanup (only paths
  under the controller nginx roots, self-signed directory only for the
  self-signed auto-cert case). Add and modify are node-served too:
  `POST /api/certs` and `POST /api/certs/:id` call `certs.create`/`certs.update`
  (record plus optional PEM pair, atomic bounded writes, per-node legacy-id
  allocation) and return the controller API shape for the local node. The
  controller-to-controller sync route (`PUT /api/cert_sync`) is node-served too:
  it validates the payload, writes the pair through the node record with the
  old nginx test/reload/rollback semantics and no longer writes a controller
  certificate row. The renewal cron now has a node-only pass: after the
  controller-row loop it scans
  the local node and every enabled runtime node with `certs.list` (auto_cert),
  skips records covered by a controller row, plans due state with
  `renewal.plan` (threshold-based, no ARI for node-only records) and dispatches
  `renewal.run` per due record. Import is node-served too: `POST /api/cert_import`
  resolves the local pair, reads the PEMs, updates an existing node record by
  `ssl_certificate_path` (carrying over its config) or creates one on the local
  node; runtime selection and outside-root pairs are rejected. Self-signed
  generation and re-issuance are node-served too: `POST /self_signed_cert`
  creates a metadata record, generates the pair and updates it with the final
  `<slug>_<legacy_id>` paths; `POST /self_signed_cert/:id` regenerates in place.
  The cert-store artifact now only serves the auxiliary recommendation,
  discover and parse-archive routes; no certificate record, file, import, sync
  or self-signed route remains registered on it.
- **D1B engine**: `cert-store-node` now performs ACME renewal itself with
  lego v5. `renewal.run` receives a scoped capability (account key and
  registration, CA/proxy, HTTP-01 port or DNS-01 provider and env, bundle,
  profile, preferred chain, must staple, common name) and a target
  (`uid`/`legacy_id`/`filename`). It rebuilds the lego resource from the
  sealed material, renews, writes the certificate/key pair atomically at the
  recorded paths, re-seals the new material and updates the node record
  (fingerprint, `not_after`, status, last error/attempt) in one transaction.
  Errors never carry key bytes; the connection layer does not log the
  capability.
- **Controller configuration plane**: the renewal cron keeps the due decision
  (ARI/threshold) but no longer runs ACME. `internal/modules/certstore/noderenewal`
  renders the scoped capability from the controller ACME account and DNS
  credential, resolves the owning node, activates the module, seeds the record
  when missing and dispatches `renewal.run`. The local full core hosts the same
  module (local module spec) and receives the certificate material during the
  seed because it is the owner; runtime owners are seeded metadata-only until
  the D3 material migration.
- **D3 material migration**: an admin dry-run/real endpoint
  (`POST /api/cert_material/migrate`) walks every controller certificate to its
  owning node: it ensures the module and record, probes `certs.material_status`
  and (unless `dry_run` is set) seeds the certificate resource to the owner with
  the transitional sealing key and verifies the fingerprint. With
  `remove_controller_material` it then clears the controller copy only after the
  owner reports material; the certificate row and files stay (the row remains
  for ARI/scheduler orchestration). A lazy path also runs before each renewal.
  Before a renewal the controller probes the
  owner record with `certs.material_status`; when the record was seeded
  metadata-only it re-seeds the certificate resource to the owner (never to
  another node), derives the transitional sealing key for that node, verifies
  the persisted fingerprint and only then dispatches `renewal.run`. The
  controller keeps its copy until the certificate HTTP surface moves, so this
  is a copy; a certificate that is never renewed is not migrated yet and the
  route cutover waits for the bulk migration.
- **Transitional read model**: after a node renewal the controller updates its
  own certificate row status/attempt/error and keeps notifications. Runtime
  owners keep replica sync through the existing `acme-node` export path until
  replication becomes a node-to-node task; the local node keeps the existing
  `SyncToRemoteServer` push.

Known transitional limits (tracked in the migration plan):

1. Runtime-owned certificate material is migrated lazily on the first
   renewal (D3); a certificate that is never renewed still has its material only
   in the controller, so the bulk migration is required before the certificate
   route cutover.
2. The controller still reads the leaf through `acme-node` for the ARI
   decision; moving ARI into the node plan is part of the next step.
3. The certificate record and file routes run on `cert-store-node`; the
   `cert-store` controller artifact only serves the auxiliary recommendation,
   discover and parse-archive routes. The controller certificate table stays
   authoritative for the renewal cron and the read-only transition depends on
   the D3 bulk migration.
4. `renewal.run` and `certs.seed` dispatch with the module `action`
   permission (not `secrets`); the capability stays in memory, but a stronger
   audit grant is required before the read/write cutover.
5. The transitional sealer key is derived from the controller crypto secret
   for every node during the migration; a rotation invalidates previously
   sealed node material (documented in the seeder). Node-local key provisioning
   replaces the derivation before the route cutover.
6. Issuance (as opposed to renewal) still runs through the controller/acme-node
   orchestration; moving it is the next Phase 3 step after D3 and the route
   cutover.

## Implementation sequence

1. **Renewal state on the node record** — add the renewal state fields
   (`auto_cert`, `status`, `last_error`, `last_attempt_at`,
   `last_auto_renew_at`, `next_auto_renew_at`,
   `last_renewal_info_check_at`, `auto_renew_schedule_fingerprint`,
   `last_expiry_notify_*`, `last_deployment_*`) to the certificate module
   record; `certs.list`/`certs.get` expose them and `certs.update` writes the
   status/schedule back; close D1.
2. **Renewal cron to node plans** — the controller asks each node's
   `renewal.plan` (ARI-aware once the plan gets the certificate PEM from
   `acme-node`) for due certificates, runs the existing key-safe execution
   (node `acme-node` or the local engine), writes the status back with
   `certs.update`, records audit and notifies.
3. **Material and record seeding** — seed every certificate to its owning node
   (material included for the local node, metadata for runtime nodes) and keep
   the execution paths unchanged; verify fingerprints.
4. **Record surface cutover (reads)** — dispatch `GET /api/certs` and
   `GET /api/certs/:id` to the node module after a seed, strict 409 when
   absent; close D2.
5. **Record surface cutover (writes)** — import, delete, modify and download
   run on the node; the controller table becomes read-only; close D3.
6. **Aggregate inventory and UI** — the controller lists certificates across
   nodes at runtime; the UI shows the owning node and its module state.
7. **Cleanup** — remove the controller certificate table and the legacy
   controller fallbacks after the retained read-only release.

## Test strategy

- Unit: capability validation, renewal action against a fake ACME server,
  material sealing and fingerprint verification, plan aggregation.
- Integration: local Docker controller + remote `192.168.2.30` node; seed,
  renew (with a test ACME directory), verify, rollback.
- Migration: export/import counts, fingerprint diffs, no plaintext material in
  any controller log or database file after the cutover.
- Failure: offline node, expired/deleted material, ACME failure, half-written
  files, retry idempotency.

## Open questions

1. D1: move the renewal state/decisioning to the certificate module and keep
   the existing node execution path (recommended), or move the whole ACME engine
   into the module?
2. D2: transitional per-node integer ids (recommended) or `uid` in the API now?
3. Is a test ACME directory available in the integration environment, or should
   renewal tests use a fake `lego` client seam?
4. How long must the controller keep the read-only certificate table before the
   cleanup release?
