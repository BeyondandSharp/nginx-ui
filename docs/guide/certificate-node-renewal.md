# Certificate Renewal on Nodes (Design)

> Status: design proposal. Nothing in this document is implemented yet.

## Goal

A node may renew the certificates it owns without a round trip to the core.
A certificate has exactly one owner: the node where it was issued, or the full
core (`0`) when it was issued locally. Only the owner renews. Certificates
copied to another node for serving are replicas: a replica receives renewed
material and never renews it.

This makes certificate lifecycle local to the node that can actually solve the
challenge and write the files, while the full core stays the source of truth
for the records, notifications and deployment plan.

## Non-goals

- Changing how a full core issues or renews its own certificates.
- Node-to-node certificate transfer without the core.
- A database on a headless node. Node state lives in the module data directory.
- Multiple full cores managing the same node concurrently.

## Model

### Owner and replicas

| Role | Meaning | May renew |
| --- | --- | --- |
| Owner | `model.Cert.IssueNodeID` matches the node, or `0` for the full core | Yes |
| Replica | A node in `SyncNodeIds` or referenced by a site/namespace that loads the certificate | No |

`SyncNodeIds` keeps its current meaning: extra deployment targets. The owner is
never added to it. The replica set is computed exactly as today
(`SyncNodeIds` plus referencing nodes), then the owner is removed.

A certificate is either core-owned or node-owned. Ownership changes only through
an explicit transfer (re-issue on the target node), never as a side effect of a
sync.

### New certificate field

```go
type Cert struct {
    // ... existing fields
    IssueNodeID uint64 `json:"issue_node_id" gorm:"index"`
    // 0 means the full core issued and renews it.
}
```

`IssueNodeID` is set once by `issueRuntimeCertificate` and by the local issuance
path (left `0`). A migration adds the column with `0`.

### What the node stores

Each owned certificate becomes a renewal spec in the module data directory
(`NGINX_UI_MODULE_DATA_DIR`), one file per certificate so a corrupt spec cannot
break the others:

```json
{
  "spec_version": 7,
  "cert_id": 42,
  "owner_node_id": 3,
  "name": "example.com",
  "domains": ["example.com", "www.example.com"],
  "cert_path": "/etc/nginx/ssl/example.com.crt",
  "key_path": "/etc/nginx/ssl/example.com.key",
  "challenge_method": "http01",
  "http_port": "9180",
  "key_type": "P256",
  "must_staple": false,
  "enable_common_name": false,
  "ca_dir": "https://acme-v02.api.letsencrypt.org/directory",
  "email": "ops@example.com",
  "preferred_chain": "",
  "account": {
    "key_pem": "<encrypted>",
    "registration": "<encrypted>"
  },
  "dns": {
    "provider": "cloudflare",
    "env": { "CF_DNS_API_TOKEN": "<encrypted>" }
  },
  "renew_before_days": 30,
  "retry": { "base_seconds": 3600, "max_seconds": 43200 }
}
```

`account` and `dns` are encrypted at rest. The renewal result is a separate
file per certificate:

```json
{
  "spec_version": 7,
  "cert_id": 42,
  "status": "failure",
  "attempted_at": "2026-11-07T06:00:00Z",
  "error": "dns provider: ...",
  "next_attempt_at": "2026-11-07T12:00:00Z",
  "lease_until": "",
  "last_success": {
    "attempted_at": "2026-11-07T02:00:00Z",
    "not_after": "2027-02-05T01:59:59Z",
    "fingerprint": "SHA256:...",
    "spec_version": 7
  }
}
```

The latest attempt and the last success are recorded separately: a failure
after a success must not hide the renewed material from a controller that has
not polled yet. The controller reconciles when `last_success.attempted_at` is
newer than its record.

The controller never writes these files directly. It uses module actions, so
the node's module remains the only writer and permission checks stay in one
place.

## Architecture

```text
                controller (full core)
  ┌──────────────────────────────────────────────┐
  │ cert DB (owner, paths, status)               │
  │ issue / transfer / delete ──► spec push      │
  │ reconcile ◄── status + export ──┐            │
  │ deploy replicas ────────────────┼──► nodes   │
  └─────────────────────────────────┼────────────┘
                                    │ signed HTTPS
  ┌─────────────────────────────────┼────────────┐
  │ node (headless core)            ▼            │
  │  module host                                 │
  │   └─ nginx-acme worker                       │
  │        ├─ spec store (encrypted)             │
  │        ├─ scheduler tick (manifest schedule) │
  │        ├─ lego obtain (http01 / dns01)       │
  │        └─ result store                       │
  │  nginx + certificate files                   │
  └──────────────────────────────────────────────┘
```

## Scheduling on the node

The module host gains one generic capability: a manifest may declare scheduled
actions.

```json
{
  "schedule": [
    { "action": "acme.renew_tick", "every": "60s", "timeout": "15m" }
  ]
}
```

The host starts a scheduled worker after the module is installed and enabled,
restarts it when the module settings change, and stops it when the module is
disabled or uninstalled. A schedule is a module concern, not certificate logic
in the node core.

`acme.renew_tick` keeps the certificate decision local:

1. Read every spec whose `owner_node_id` equals this node.
2. Skip when a valid lease is held for the certificate.
3. Read `not_after` from the certificate file. Renew when
   `not_after - now <= renew_before_days`.
4. Respect `next_attempt_at` from the result file after a failure.
5. Acquire a lease (compare-and-swap in the result file), run `acme.issue` with
   the spec's material, then release the lease.

A tick is bounded: at most one renewal per certificate at a time, with jitter
derived from the certificate ID so a fleet does not renew in lockstep.

## Protocol

All controller-to-node calls use the existing signed module action channel and
the `secrets` permission.

| Action | Sensitive | Purpose |
| --- | --- | --- |
| `acme.spec.set` | yes | Create or replace one spec; `spec_version` must be newer |
| `acme.spec.remove` | yes | Revoke and delete one spec |
| `acme.spec.list` | no | Metadata only: cert IDs, versions, paths, owner, due state |
| `acme.renew_now` | yes | Manual renewal for one owned certificate, ignoring the schedule |
| `acme.status` | no | Result files: status, attempts, `not_after`, fingerprint, error |
| `acme.export` | yes | Return the current certificate and key PEM for the controller to store and deploy |

There is no node-to-controller call. The node has no controller credential and
the pairing direction stays one way. The controller pulls.

### Spec push

The controller pushes the full spec when:

- a node-owned certificate is issued;
- the certificate record changes (domains, paths, challenge method, account,
  DNS credential, key type, renewal threshold);
- ownership is transferred or the certificate is deleted (`spec.remove`);
- a node is enabled or reconnected (authoritative re-push of all specs owned by
  that node, which also removes stale specs).

`spec_version` is assigned by the controller per certificate and increases
monotonically. The node ignores a spec whose version is not greater than the
stored one and reports the mismatch in the result file.

### Reconciliation

A controller job (default every five minutes, plus on demand after issuance)
runs per node that owns certificates:

1. `acme.status` for all owned certificates.
2. For a success newer than the controller record: `acme.export`, store the
   material in `Resource` (encrypted at rest, as today), update paths, status,
   `LastAutoRenewAt`, `not_after` and clear `LastAutoRenewError`.
3. Trigger `SyncToRemoteServer` so replicas receive the renewed material.
4. Record the deployment result and notify on failures.
5. For a failure: store the error and `next_attempt_at`, notify once per
   backoff window.
6. Remove specs for certificates that are no longer owned by the node.

The controller also skips node-owned certificates in `GetAutoCertList`; the
local renewal worker must not touch them.

## Renewal flow

```text
tick (node) ─► due? ─► lease ─► read spec ─► lego obtain
                                              │
                     success ◄────────────────┤ failure
                        │                     │
               atomic write cert/key     write error + backoff
                        │                     │
               result success              result failure
                        │                     │
               controller reconcile ◄─────────┘
                        │
               update DB ─► notify ─► deploy replicas
```

Success writes both files through a temporary file in the same directory
followed by `rename`, with `fsync` before the rename. A failure never truncates
the existing certificate pair; the old pair keeps serving until the next
attempt.

## Fencing and ownership

Three independent checks keep a replica from renewing:

1. **Data**: the controller only pushes specs for certificates the node owns.
2. **Execution**: the spec carries `owner_node_id`; the module refuses to renew
   when it does not match the configured node identity.
3. **UI**: a replica certificate shows its owner and has no renew control.

Additional rules:

- `spec_version` makes replay of an old push impossible.
- A lease in the result file prevents two ticks from renewing the same
  certificate; the lease has a short TTL and is refreshed during the attempt.
- The controller's local renewal worker filters out `IssueNodeID != 0`.
- A node identity is the controller's node ID, exported to the module as
  `NGINX_UI_NODE_ID`. The module never accepts a spec for another node.

### Ownership transfer

1. The controller issues the certificate on the target node
   (`IssueNodeID = target`).
2. It pushes a new spec to the target and `acme.spec.remove` to the old owner.
3. It updates the replica set (the old owner may stay as a replica if it still
   serves the certificate) and deploys the material.
4. If the old owner is offline, the authoritative re-push on reconnect removes
   the revoked spec.

A node that is deleted or disabled leaves orphaned certificates. The UI lists
them with their owner and offers two actions: transfer to another node
(re-issue) or take ownership on the full core. Orphans are never renewed by a
replica.

## Security

- Account keys and DNS credentials are encrypted at rest in the module data
  directory. The module creates a random 32-byte key file with mode `0600` on
  first use and uses AES-256-GCM. This protects backups and file copies; it does
  not protect against a process running as the same user, which is already
  outside the node's threat model.
- Specs and secrets are only accepted over the signed, paired channel and are
  audited as sensitive module actions.
- Certificate files are written `0644`, key files `0600`.
- `acme.export` is sensitive and audited; the controller stores the material in
  `Resource` (encrypted by GORM's `aes` serializer).
- The node never stores a controller credential.

## Failure handling

| Situation | Behavior |
| --- | --- |
| Challenge fails | Keep the old pair, store the error, retry with exponential backoff (1h, 2h, 6h, 12h cap) |
| Certificate already expired | Renewal still attempts; the controller raises a notification |
| Spec mismatch | Ignore the spec, report `spec_version` mismatch; controller re-pushes |
| Lease held | Skip the tick; the next tick retries |
| Module disabled or uninstalled | Renewal stops; module data remains (a full uninstall removes it and the controller re-pushes on reinstall) |
| Node clock skew | Compare against `not_after` with a five minute tolerance; the controller's record wins on conflict |
| Controller offline | The node keeps renewing; results accumulate until the next reconcile |
| Controller unreachable for longer than the backoff window | The result file keeps the latest attempt and the last success; no queue grows without bound |

## Changes by component

### Controller

- `model.Cert`: add `IssueNodeID`; migration and query regeneration.
- `api/certificate/runtime_issue.go`: set `IssueNodeID` and push the initial
  spec after success.
- `internal/cert`: exclude node-owned certificates from `AutoCert`; add the
  reconcile job; source replica deployment from `Resource` when the files are
  not on the controller; exclude the owner from the replica set.
- `api/certificate`: ownership transfer, spec re-push, manual renewal through
  the owner, UI fields.
- Frontend: owner/replica labels, node-scoped certificate list, renew button
  only on the owner.

### Node

- Module manifest: `schedule` capability; host scheduler in `coremodules`.
- `nginx-acme`: spec store with encryption, result store, `acme.spec.*`,
  `acme.renew_tick`, `acme.renew_now`, `acme.status`, `acme.export`, atomic
  writes, lease handling.
- `NGINX_UI_NODE_ID` in the module environment.
- The HTTP-01 solver keeps using the challenge port that nginx proxies to
  (`/.well-known/acme-challenge/` → `http_port`), so renewal does not compete
  with nginx for port 80.

## Alternatives considered

| Alternative | Why not |
| --- | --- |
| Controller schedules and dispatches renewal to the owner | Simpler and useful as a first step, but the node cannot renew while the controller is offline, and every renewal needs a live controller |
| Any node may renew a replica | The node may not have the account key, DNS credentials or write access to the served paths; two nodes could renew concurrently and consume rate limits |
| Node-to-node sync after renewal | Bypasses the record, notification and deployment bookkeeping; the core stays the source of truth |
| A small database on the node | Contradicts the headless profile; specs and results fit the module data directory |
| Node pulls specs from the controller | The node has no controller credential; the pairing direction stays one way |

## Testing plan

- Unit: spec encryption, `spec_version` fencing, due calculation, lease
  compare-and-swap, atomic write and failure rollback, result backoff.
- Host scheduler: starts, restarts and stops scheduled workers; a slow action
  does not block other modules.
- Module actions: `spec.set` with an older version, mismatched owner, missing
  account material, export permission.
- Controller reconcile: success updates the record and deploys exactly to
  replicas, failure stores the error, stale specs are removed, an offline node
  is re-pushed on reconnect.
- Integration: two fake nodes (owner and replica) against a local Pebble ACME
  server; the owner renews while the replica refuses the same spec.
- Regression: core-owned certificates keep renewing through the existing path.

## Rollout

1. Add `IssueNodeID` and the ownership checks; the controller still renews
   node-owned certificates by dispatching to the owner (the smaller fix).
2. Add the scheduler, spec store, actions and encryption behind a
   `cert.node_renewal` setting, disabled by default.
3. Enable per node; new node-issued certificates get a spec, and the controller
   stops renewing them locally.
4. Backfill existing node-issued certificates with a spec when the node is
   reachable; until then the dispatch path remains the fallback.
5. Remove the fallback and the flag once the fleet is migrated.

Rollback: disable the setting. The controller resumes dispatching renewals to
the owner; specs remain on disk but the schedule is inert.

## Open questions

- ARI (draft-ietf-acme-ari) support on the node: the controller currently uses
  it for scheduling. Either the node implements ARI or the controller keeps a
  coarse `renew_before_days` policy for node-owned certificates.
- DNS credential distribution: per-certificate opt-in, or all node-owned
  DNS-01 certificates? An opt-out per certificate would keep sensitive
  credentials on the controller for high-value zones.
- Whether a replica may ever act as a fallback renewer when the owner is
  permanently gone. The default is no; transfer is an explicit action.
- Account key rotation: when the ACME account changes, the controller must
  re-push every spec for that node.
