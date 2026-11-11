# Certificate Store and Renewal Node Migration (Design Baseline)

> Status: Phase 3 implementation design. The node module foundation has landed
> (certificate records, files, sealed material, `renewal.plan`), but the
> controller certificate routes and the renewal cron are not wired to it yet.
> This page records the target architecture, the decisions that must be made
> before the cutover, and the implementation sequence. It complements the
> [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md)
> and the [Certificate Renewal on Nodes](./certificate-node-renewal.md) guide.

## Current state

| Layer | State |
| --- | --- |
| Node module | `cert-store-node` (`cmd/nginx-cert-store-node-module`) over `internal/nodedb` + `certshard`: `certs.seed/list/get/delete/status`, read-only `renewal.plan`; material sealed with the node Sealer |
| Controller seeder | `internal/modules/certstore/nodeseed`: metadata by default, material only on request; idempotent, never writes the controller database |
| Controller routes | the certificate store HTTP surface still runs in the `cert-store` controller artifact against the controller database |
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

### D1. Where does ACME renewal execute?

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

### D2. External identity and the UI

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

## Implementation sequence

1. **Renewal state on the node record** — add the renewal state fields
   (`auto_cert`, `status`, `last_error`, `last_attempt_at`,
   `last_auto_renew_at`, `next_auto_renew_at`,
   `last_renewal_info_check_at`, `auto_renew_schedule_fingerprint`,
   `last_expiry_notify_*`, `last_deployment_*`) to the certificate module
   record; `certs.list`/certs.get` expose them and `certs.update` writes the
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
