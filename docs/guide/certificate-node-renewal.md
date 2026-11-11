# Certificate Renewal on Nodes

> Phase 3 in progress (decisions D1B/D2B): `cert-store-node` owns
> certificate records, files and sealed material on the node database, keeps
> the transitional integer `legacy_id`, and now executes ACME renewal itself
> (`renewal.run` with a scoped capability). The controller keeps the due
> decision and dispatches; it no longer runs ACME renewal. The certificate
> HTTP routes and the runtime-owned material migration are the remaining
> steps, recorded in the migration plan and the certificate design page. (Design)

> Status: partially implemented. `IssueNodeID` is recorded at issuance, and
> automatic renewal asks the origin node for the leaf certificate and dispatches
> `acme.issue` through its `acme-node` module. Short-lived node certificates use
> the same ARI schedule as local ones; longer-lived ones use the renewal
> threshold. After renewal the material is copied from the origin node to the
> explicit `SyncNodeIds` replicas through a transactional apply. Discovering
> referencing nodes, the renewal-spec store in the module data directory and the
> handover flow are still design.

## Goal

Certificate renewal follows the same capability rule as every other feature:

1. If the node has a healthy `acme-node` module, the node renews its own
   certificates.
2. If the node does not have the capability, the controller uses its own
   certificate capability to renew and syncs the result to the node.
3. If the capability cannot be produced on the controller either, renewal is
   disabled and the UI says so.

A certificate still records where it was issued (`IssueNodeID`), because that
is where its key material and challenges live. Origin is not the whole
decision: the executor is resolved from module availability at renewal time,
with the controller as the fallback for a certificate that originated on a
node. Certificates copied to a node for serving are replicas and never renew.

## Governing model: capability resolution

The rule is not specific to certificates. Every capability resolves to one of
three outcomes:

| Outcome | Condition | Example |
| --- | --- | --- |
| Node | The node has a healthy module for the capability | Dashboard metrics, terminal, self-check |
| Controller | The node lacks it, and the controller can produce the same result | Certificate issuance and renewal, DNS records |
| Disabled | Neither side can produce it, or the capability cannot leave the node | A node-local shell when the terminal module is absent |

Two properties make the controller fallback possible:

- **Portability**: the result can be produced elsewhere and delivered. A
  certificate and key can be written to the node; a shell on the node cannot.
- **State ownership**: the controller must hold the material needed to produce
  the result (ACME account, DNS credential, certificate files).

Certificates are portable: the controller can issue and then write the files to
the node. Terminal and metrics are node-local: without the module on the node
the capability is disabled, not borrowed.

Capability resolution belongs to the platform, not to each feature. The module
registry already exposes what a node has; the missing piece is an explicit
resolution result (node / controller / disabled, with a reason) that both the
API and the navigation contract can use.

## Non-goals

- Moving the controller's in-process issuance into the module in this design.
  The resolution treats the controller's capability as available either way;
  the move is a follow-up (see Rollout).
- Node-to-node certificate transfer without the core.
- A database on a headless node. Node state lives in the module data directory.
- Multiple full cores managing the same node concurrently.

## Model

### Origin, executor and replicas

`IssueNodeID` records the origin: `0` when the full core issued the
certificate, otherwise the node that did. It tells the controller where the
material was written, not who must renew it forever.

The renewal executor is resolved when renewal is due:

| Origin | Node module | Executor | Behavior |
| --- | --- | --- | --- |
| Node | Healthy and enabled | Node | The node renews from its own spec; the controller reconciles the result |
| Node | Absent, disabled or unhealthy | Controller | The controller renews with its own capability and syncs the files to the node (see "Handover") |
| Controller | Any | Controller | The controller renews and syncs replicas, as today |
| Any | Replica on that node | Never the replica | A replica only receives material |

"Node has the module" means installed, enabled and healthy. A registered but
unhealthy module is treated as absent.

`SyncNodeIds` keeps its current meaning: extra deployment targets. The origin
node is not automatically a replica; the replica set is computed as today
(`SyncNodeIds` plus referencing nodes), then the executor is removed when the
executor is the node. The current implementation copies renewed node material
to the explicit `SyncNodeIds` only; discovering referencing nodes is pending.

A certificate never changes its origin as a side effect of a sync. Moving the
executor to a node requires an explicit handover (re-issue on that node).

### New certificate field

```go
type Cert struct {
    // ... existing fields
    IssueNodeID uint64 `json:"issue_node_id" gorm:"index"`
    // 0 means the full core issued it. The renewal executor is resolved
    // from module availability; see "Origin, executor and replicas".
}
```

`IssueNodeID` is set once by `issueRuntimeCertificate` and by the local issuance
path (left `0`). A migration adds the column with `0`.

### What the node stores

Each certificate whose executor is this node becomes a renewal spec in the
module data directory. A controller-executed certificate has no spec on any
node.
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
  │ cert DB (origin, executor, paths, status)    │
  │ issue / handover / delete ──► spec push      │
  │ reconcile ◄── status + export ──┐            │
  │ deploy replicas ────────────────┼──► nodes   │
  └─────────────────────────────────┼────────────┘
                                    │ signed HTTPS
  ┌─────────────────────────────────┼────────────┐
  │ node (headless core)            ▼            │
  │  module host                                 │
  │   └─ acme-node worker                       │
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

`acme.renew_tick` only runs for certificates whose executor is the node:

1. Read every spec whose `owner_node_id` equals this node and that the
   controller still assigns to it.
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
| `acme.spec.list` | no | Metadata only: cert IDs, versions, paths, executor, due state |
| `acme.renew_now` | yes | Manual renewal for one certificate the node executes, ignoring the schedule |
| `acme.status` | no | Result files: status, attempts, `not_after`, fingerprint, error |
| `acme.export` | yes | Return the current certificate and key PEM for the controller to store and deploy |

There is no node-to-controller call. The node has no controller credential and
the pairing direction stays one way. The controller pulls.

### Spec push

The controller pushes the full spec when:

- a certificate is issued on the node, so the node becomes the executor;
- a certificate is handed over to the node (explicit transfer, or an
  operator-enabled handover when the module is installed);
- the certificate record changes (domains, paths, challenge method, account,
  DNS credential, key type, renewal threshold);
- the executor moves to the controller or the certificate is deleted
  (`spec.remove`);
- a node is enabled or reconnected (authoritative re-push of all specs executed
  by that node, which also removes stale specs).

`spec_version` is assigned by the controller per certificate and increases
monotonically. The node ignores a spec whose version is not greater than the
stored one and reports the mismatch in the result file.

### Reconciliation

A controller job (default every five minutes, plus on demand after issuance)
runs per node that executes certificates:

1. Resolve the capability. If the node's `acme-node` module is absent,
   disabled or unhealthy, hand every certificate that originated on the node
   back to the controller (see "Handover") and remove its spec.
2. `acme.status` for the certificates executed by the node.
3. For a success newer than the controller record: `acme.export`, store the
   material in `Resource` (encrypted at rest, as today), update paths, status,
   `LastAutoRenewAt`, `not_after` and clear `LastAutoRenewError`.
4. Trigger `SyncToRemoteServer` so replicas receive the renewed material.
5. Record the deployment result and notify on failures.
6. For a failure: store the error and `next_attempt_at`, notify once per
   backoff window.
7. Remove specs for certificates the node no longer executes.

The controller's local renewal worker only handles certificates whose executor
is the controller: controller-origin certificates, and node-origin certificates
handed back because the node lost the capability.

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

## Fencing and executor selection

Three independent checks keep a replica from renewing:

1. **Capability**: the controller pushes a spec only when the node's module is
   healthy and the resolved executor is the node.
2. **Execution**: the spec carries `owner_node_id`; the module refuses to renew
   when it does not match the configured node identity.
3. **UI**: a certificate executed by the controller (including a replica) shows
   its executor and has no node-side renew control.

Additional rules:

- `spec_version` makes replay of an old push impossible.
- A lease in the result file prevents two ticks from renewing the same
  certificate; the lease has a short TTL and is refreshed during the attempt.
- The controller's local renewal worker only handles certificates whose
  executor is the controller.
- A node identity is the controller's node ID, exported to the module as
  `NGINX_UI_NODE_ID`. The module never accepts a spec for another node.

### Handover

**Node to controller** (the node lost the capability):

1. The reconcile job detects that the module is absent, disabled or unhealthy.
2. If the node is reachable, the controller exports the certificate pair first
   and stores it in `Resource`, so the record and replicas can be served.
3. The controller removes the spec and renews with its own capability when due.
   HTTP-01 may require the challenge to be solvable on the controller; DNS-01
   is independent of the node. If the controller cannot solve the challenge,
   renewal is disabled and the UI warns before expiry.

**Node to node** (explicit transfer):

1. The controller issues the certificate on the target node.
2. It pushes a spec to the target and `spec.remove` to the old executor.
3. It updates the replica set and deploys the material.
4. If the old node is offline, the authoritative re-push on reconnect removes
   the revoked spec.

**Controller to node** (explicit handover, or automatic when the module is
installed and the operator enables it):

1. The controller issues on the node (`IssueNodeID = node`).
2. It pushes the spec; the controller stops renewing that certificate.
3. The controller keeps its own copy in `Resource` for records and replicas
   until the node confirms the first renewal.

A node that is deleted or disabled leaves certificates whose origin no longer
exists. The UI lists them with their last known executor and offers transfer to
another node or to the controller. Replicas never renew.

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
| Node module removed or unhealthy | The next reconcile hands its node-origin certificates back to the controller; if the controller cannot solve the challenge, renewal is disabled with a warning |
| Node module installed later | The certificate stays controller-executed; an operator can hand it over explicitly |
| Node clock skew | Compare against `not_after` with a five minute tolerance; the controller's record wins on conflict |
| Controller offline | The node keeps renewing; results accumulate until the next reconcile |
| Controller unreachable for longer than the backoff window | The result file keeps the latest attempt and the last success; no queue grows without bound |

## Changes by component

### Controller

- `model.Cert`: add `IssueNodeID`; migration and query regeneration.
- `api/certificate/runtime_issue.go`: set `IssueNodeID` and push the initial
  spec after success.
- `internal/cert`: resolve a capability per node (module installed, enabled,
  healthy); the local worker handles controller-executed certificates; add the
  reconcile and handover job; source replica deployment from `Resource` when
  the files are not on the controller; exclude the executor from the replica
  set.
- `api/certificate`: node-to-controller and node-to-node handover, spec re-push,
  manual renewal through the executor, UI fields.
- Frontend: executor and capability labels (node / controller / disabled),
  node-scoped certificate list, renew control only where the capability is
  available, and a warning when renewal is disabled.

### Node

- Module manifest: `schedule` capability; host scheduler in `coremodules`.
- `acme-node`: spec store with encryption, result store, `acme.spec.*`,
  `acme.renew_tick`, `acme.renew_now`, `acme.status`, `acme.export`, atomic
  writes, lease handling.
- `NGINX_UI_NODE_ID` in the module environment.
- The HTTP-01 solver keeps using the challenge port that nginx proxies to
  (`/.well-known/acme-challenge/` → `http_port`), so renewal does not compete
  with nginx for port 80.

## Alternatives considered

| Alternative | Why not |
| --- | --- |
| Controller always renews and dispatches the result | Works without node autonomy; useful as the fallback when the node lacks the module, but the node cannot renew while the controller is offline |
| Any node may renew a replica | The node may not have the account key, DNS credentials or write access to the served paths; two nodes could renew concurrently and consume rate limits |
| Node-to-node sync after renewal | Bypasses the record, notification and deployment bookkeeping; the core stays the source of truth |
| A small database on the node | Contradicts the headless profile; specs and results fit the module data directory |
| Node pulls specs from the controller | The node has no controller credential; the pairing direction stays one way |

## Testing plan

- Unit: spec encryption, `spec_version` fencing, due calculation, lease
  compare-and-swap, atomic write and failure rollback, result backoff.
- Host scheduler: starts, restarts and stops scheduled workers; a slow action
  does not block other modules.
- Module actions: `spec.set` with an older version, mismatched executor,
  missing account material, export permission.
- Capability resolution: a node without the module resolves to the controller;
  a disabled or unhealthy module resolves to the controller; neither side
  resolves to disabled.
- Controller reconcile: success updates the record and deploys exactly to
  replicas, failure stores the error, stale specs are removed, an offline node
  is re-pushed on reconnect, a node that lost the module is handed back.
- Integration: two fake nodes (origin and replica) against a local Pebble ACME
  server; the origin renews while the replica refuses the same spec.
- Regression: controller-executed certificates keep renewing through the
  existing path.

## Rollout

1. Add `IssueNodeID` and capability resolution. Existing node-origin
   certificates are executed by the controller until the node is upgraded, and
   are handed back automatically if the node loses the module.
2. Add the scheduler, spec store, actions and encryption behind a
   `cert.node_renewal` setting, disabled by default.
3. Enable per node. New certificates issued on the node get a spec and the
   controller stops renewing them locally.
4. Backfill existing node-issued certificates with a spec when the node is
   reachable; until then the controller path remains the fallback.
5. Move controller issuance from the in-process path to the same `acme-node`
   module, so both sides resolve the same capability.
6. Remove the flag once the fleet is migrated.

Rollback: disable the setting. The controller resumes executing renewals for
node-origin certificates; node specs remain on disk but the schedule is inert.

## Decisions and remaining questions

| Topic | Decision |
| --- | --- |
| Renewal executor | Resolved by capability resolution: node module if healthy, otherwise the controller, otherwise disabled |
| Replica renewal | Never; a replica only receives material |
| ARI | Start with the fixed advance days the controller already uses (a validity at or below the threshold renews at half its lifetime). Add ARI on the node only when short-lived (≤ 10 days) certificates are supported there, including the `replaces` field; fall back to the threshold when ARI is unavailable |
| DNS credentials | Per-credential opt-in (`DnsCredential.AllowNodeRenewal`), default off; unauthorized certificates are executed by the controller with the credential passed per request. Restrict tokens to the zones they need |
| ACME account rotation | Mandatory: the spec carries `account_fingerprint`; an email or CA change re-registers the account and must re-push every node-executed certificate for it before the next renewal |
| Handover policy | Automatic node → controller when the capability disappears; controller → node only on explicit handover (or an operator-enabled setting) |
| Controller capability source | The controller currently issues locally in-process. The uniform model wants the controller to run the same `acme-node` module; until then, "controller capability" means the in-process path plus the module for node dispatch |

Remaining questions:

- When a node gains the module later, should its controller-executed
  certificates move to the node automatically or wait for an explicit handover?
  (Proposed: explicit, with a bulk action in the UI.)
- Should a replica be allowed to take over as executor when the origin is
  permanently gone, or stay a manual promote action only? (Proposed: manual
  only; a replica never renews on its own.)
- If the controller and a node both change a controller-executed record while
  the node was offline, which side wins? (Proposed: the node's material wins
  when it is newer; the controller wins for metadata.)
