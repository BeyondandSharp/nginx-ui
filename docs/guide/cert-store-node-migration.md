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

- **Option A (recommended): on the node.** The `acme-node` module already
  performs node-side issuance with configuration pushed by the controller.
  Extend it with a renewal action (or let `cert-store-node` call the node
  capability through the module host) so the private key never leaves the node.
  The controller passes a short-lived, scoped ACME account/DNS credential and
  the certificate resource reference; nothing persistent is stored on the node.
- **Option B: on the controller with write-back.** The controller renews with
  material read from the node `certs.material` action, then writes the new
  material back with `certs.seed`. Simpler to build from the current code, but
  the private key transits the controller in memory and violates the "keys
  never leave the owning node" invariant; it needs an explicit, audited
  exception.

Option A is the plan-conformant choice and reuses the existing `acme-node`
execution path; it needs a scoped capability handshake and a renewal action.

### D2. External identity and the UI

Node certificate records use a UUID `uid`. The current certificate API uses
the controller integer `id` in paths (`/api/certs/:id` for download, modify,
delete, revoke). Two options:

- **Option A (recommended): expose `uid` as the certificate id** in the API
  and UI for every node, and keep the controller's legacy integer id in the
  seed payload (`payload.legacy_id`) for one release so bookmarks and
  cross-references can be resolved. Requires a frontend change (`:id` to
  `:uid`) and a controller mapping for the legacy import.
- **Option B: keep integer ids on the node database** for the local node and
  map remote uids to integers in the controller. Cheaper for the local UI but
  keeps node-local integers as external identifiers, which the ownership
  contract forbids for cross-node references.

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

1. **Capability and renewal action** — extend `acme-node` (or add a
   `certs.renew` action to `cert-store-node`) with a scoped ACME/DNS
   capability; close D1.
2. **Renewal cron to node plans** — the controller asks each node's
   `renewal.plan` for due certificates, dispatches the renewal task to the
   owning node, records status and audit, and notifies. Keep ARI in the
   controller decision until the node plan parses ARI.
3. **Renewal state on the node** — move `LastAutoRenewAt`, ARI cache,
   `Status`, `LastError` and the schedule fingerprint onto the node record;
   the controller reads them through `certs.list/get`.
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

1. D1: node-executed renewal (recommended) or controller with audited
   write-back?
2. D2: `uid` as the public certificate id (recommended) or integer mapping?
3. Is a test ACME directory available in the integration environment, or should
   renewal tests use a fake `lego` client seam?
4. How long must the controller keep the read-only certificate table before the
   cleanup release?
