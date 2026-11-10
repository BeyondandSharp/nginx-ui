# Module Storage Contract (Design Baseline)

> Status: design baseline, partially implemented. This page defines how a
> builtin or an artifact module gets persistent storage. It extends
> [Module Structure](./module-structure.md),
> [Core, Modules and Frontend](./core-architecture.md) and
> [Module Development](./module-development.md); those pages stay normative for
> the module host, the capability resolution and the frontend. The contract,
> broker, gateway, providers and the first per-store pilots exist; see
> Implementation status. The step-by-step migration checklist lives in
> [Moving a Store Behind the Storage Contract](./module-store-adoption.md).

## Context

The API surface of every capability already lives in a module. The data those
APIs operate on lives in core tables; the pilots below read and write it through
the storage contract, while the core keeps the tables and the fallback path:

| Store | Current home | Module that serves it |
| --- | --- | --- |
| Users, sessions, tokens, passkeys, bans | `model.User`, `model.AuthToken`, `model.Passkey`, `model.BanIP`; the session cache in `internal/user` | `users-base` |
| Certificate records and material | `model.Cert`; the issuance and renewal service in `internal/cert` | `cert-store` (store), `acme` (issuance) |
| Sites, streams, snippets, access lists, ingresses, upstreams, config backups, health alert state | `model.Site`, `model.Stream`, `model.SiteConfig`, `model.ConfigBackup`, `model.AccessList`, `model.Ingress`, `model.UpstreamConfig`, `model.SiteHealthAlertState` | `nginx-management` |
| ACME accounts and keys | `model.AcmeUser` | `acme` |
| DNS credentials and domains | `model.DnsCredential`, `model.DnsDomain` | `dns` |
| Notifications and external notification channels | `model.Notification`, `model.ExternalNotify` | `notify` |
| Auto backup configuration | `model.AutoBackup` | `backup` |
| Component license inventory | `internal/license/licenses.xz` (embedded, no table) | `license` |

Three properties of the current tree shape every decision below.

- **A builtin runs in-process and reaches the core directly.** `users-base`,
  `cert-store`, `nginx-management`, `acme`, `dns`, `notify`, `backup` and
  `license` are builtins in `internal/builtinmodules`; their handlers call
  `model.UseDB()` and the core services. That works, but it makes the module API
  a thin layer over core internals, and the same code cannot run as a signed
  artifact.
- **A headless core has no database.** `cmd/agent` runs the same module host
  (`internal/agent/server.go` creates `coremodules.New`) without a database.
  `.github/scripts/check-agent-deps.sh` fails the build if the agent links
  `gorm.io/`, `Nginx-UI/model`, `Nginx-UI/query`, `Nginx-UI/api`,
  `Nginx-UI/router`, `Nginx-UI/settings` or `internal/helper`. Any store API a
  module links must therefore be standard-library only.
- **A module already has a private state directory.** `internal/modulekit` is a
  standard-library-only runtime contract: `DataDir()`, `LoadJSON`, `SaveJSON`,
  `RemoveJSON`. The directory survives upgrades and is removed only on
  uninstall. The core database is deliberately not part of it.

The module host already carries the pieces a storage contract can build on:
`agentapi.ModuleManifest` has `provides`, `capabilities`, `dependencies`,
`permissions` and `migrations`; `internal/coremodules` validates the manifest,
enforces permissions and resolves capability providers; `internal/nodemodule`
routes a capability action to a local or a remote node; `api/plugins/router.go`
executes declared SQL migrations on a third-party plugin install, records them
in the `plugin_migrations` ledger and requires the `database` permission. The
platform primitives listed in [Module Structure](./module-structure.md) are the
event bus, encryption parameters and module secrets, audit events and capability
resolution; this contract reuses all four.

`core-architecture.md` states the target: the core owns "persistence: metadata
database, migrations, and a versioned storage API for modules that need to store
records", while "the core's relational database is not exposed to modules" and
"a module on a headless node owns only its own state". This page turns that
promise into a concrete boundary. Note that the current install path executes a
manifest's `migrations` only for a third-party plugin
(`api/plugins/router.go`); a builtin does not run them yet, so the provider
migration service described below must extend the ledger to builtins and
upgrades.

### Scope

This page plans the stores named by the storage task: `users-base`,
`cert-store`, `nginx-management`, `acme`/`dns` and `notify`/`backup`/`license`.
The same contract applies afterwards to the remaining modules with records
(`ai`, `nodes`, `log-store`); `geoip`, `upgrade`, `host-mode` and `settings`
keep file or configuration stores. The log index (`log-store`) keeps its own
index format and is not part of the first contract, but it can become a
provider later.

## Constraints

| Constraint | Consequence for the contract |
| --- | --- |
| The headless core has no database and must not link GORM, `model`, `query` or `settings` | The contract types live in a standard-library-only package; a headless provider is file-backed; a DB-backed provider is only available where a database exists |
| The signed module boundary must stay meaningful | No raw database handle, no SQL and no way to read another module's records; every collection is namespaced and granted explicitly |
| Transactions matter for records that are written together (user plus token, certificate plus fingerprint, account plus registration) | A batch is atomic inside one provider; there are no cross-provider or distributed transactions |
| Some fields are secrets (`Cert.Resource`, `AcmeUser.Key`, `DnsCredential.Config`, `ExternalNotify.Config`, `AutoBackup.S3SecretAccessKey`, `User.OTPSecret`, recovery codes) | The provider encrypts at rest with the core crypto settings and redacts on read unless the caller is granted secret access; the key never leaves the core |
| The core runs migrations with GORM and gormigrate (`internal/migrate`); the plugin install path runs declared SQL with a `plugin_migrations` ledger, but builtins do not | Migrations stay provider-owned, additive and tracked; the migration service must cover builtins and upgrades, not only a third-party plugin install |
| Auth middleware resolves a user and a session before a module can be reached | The `users-base` store stays core-owned; only its API is module-owned |
| Mandatory modules (`settings`, `users-base`) cannot be uninstalled | Their stores stay core-owned and may not depend on an optional provider |
| Capability resolution is local provider, then reachable remote provider, then disabled | The contract must degrade per capability, never fall back to direct database access |
| Records are node-local today and some are replicated (`Site.SyncNodeIDs`, `Cert.IssueNodeID`, `Cert.SyncNodeIds`) | Ownership is explicit per collection and per record; writes go to the owning provider and node |
| Backup and restore copy the database | A backup must include provider rows, their schema version and enough metadata for restore to run the provider migrations |
| The agent size guard cannot grow | Any helper an artifact links must stay small and dependency-free |
| Testing runs without a database for headless paths and with SQLite for the full core | One conformance suite must pass against both the DB provider and the file provider |

## Requirements

1. A module must not receive `*gorm.DB`, a `query` handle or permission to
   execute arbitrary SQL.
2. A module must only reach records it was granted in its manifest, and a grant
   must be visible and auditable.
3. A builtin and an artifact must be able to use the same logical operations,
   even though their transports differ.
4. A store must be movable from the core into a module without changing the
   consumers' code or the frontend API.
5. A headless node must be able to satisfy the contract for state it owns
   without a database, and must report a shared store as unavailable instead of
   crashing.
6. Writes that must succeed or fail together must have a defined atomic scope.
7. Sensitive fields must be encrypted at rest by the provider and redacted by
   default.
8. Migrations must be versioned, recorded and reversible by rollback of the
   provider, not by ad-hoc SQL from a consumer.

## Options

Three shapes are possible. Each is evaluated for data ownership, latency,
upgrade and testing, plus the headless and security consequences that decide it
here.

### Option A: Core storage API exposed to modules

The core exposes a versioned generic record API (get, list, put, delete, query)
over its database. A module declares the collections it wants and receives a
client; a builtin gets an in-process client, an artifact gets an action or HTTP
client. The core owns the connection and the schema.

| Dimension | Effect |
| --- | --- |
| Data ownership | The core owns the schema; the module owns its rows logically. A bug in the namespace check exposes every row in the database |
| Latency | Lowest for a builtin (in-process); one IPC or HTTP hop for an artifact; a remote hop when the selected node differs |
| Upgrade | One central schema: a core upgrade is a risk event for every module; module upgrades cannot change their own schema independently; the API version couples all consumers |
| Testing | The store is easy to fake; integration tests need the core database; the headless path cannot be tested because it cannot provide the API |
| Headless | Unavailable: no database, and the guard forbids linking the database stack |
| Security | A generic API is the reverse database API that `core-architecture.md` rules out: cross-module reads are prevented only by the API's own ACL code |
| Verdict | Reject as the module-facing contract. Keep the generic record layer as a private implementation detail of a provider |

### Option B: Per-module schema with a migration service

The core hosts one database, but each module owns a schema or table namespace.
A migration service runs the module's declared migrations when the module is
installed or upgraded. The module gets a scoped database handle or a generated
query package. The existing `migrations` manifest field, the `plugin_migrations`
ledger and the `database` permission are the starting point.

| Dimension | Effect |
| --- | --- |
| Data ownership | The module owns its schema and rows; the core owns the server, credentials and backup. No provider boundary; any module with a handle can query another module's tables unless the SQL surface is restricted |
| Latency | Lowest: direct SQL, joins inside the module, no serialization |
| Upgrade | The best fit for relational data: a module can add columns and indexes with its own release. But migration ordering across dependent modules and destructive rollback become a public contract, and the database dialect (SQLite on the full core) leaks into every module |
| Testing | Module tests need the core database bootstrap; migration tests are real database tests; artifacts cannot use it because the agent cannot link GORM |
| Headless | Unavailable: no database, and the guard forbids GORM and `model` |
| Security | Hands the database surface to signed code. The boundary depends on never returning a raw handle, which is exactly what the option needs |
| Verdict | Keep the migration ledger as the provider's internal mechanism; do not expose a schema handle to modules |

### Option C: Core-owned store behind a capability interface

The records are owned by a **provider**: the core service or the module that
owns them. Consumers call a typed capability (a collection protocol with
domain wrappers) and never see a database handle. A local provider is reached
in-process; a remote provider is reached through the existing node dispatcher;
a headless provider is file-backed under the module data directory. The broker
grants collections from the consumer manifest and audits the access.

| Dimension | Effect |
| --- | --- |
| Data ownership | The provider owns the schema, the migrations and the encryption; the consumer owns only its view. Ownership is explicit and can move from the core to a module without changing consumers |
| Latency | In-process for a local provider (no serialization for a builtin); one signed hop for a remote provider; bounded by cursor pagination and batch calls |
| Upgrade | The provider releases independently and runs its own migrations; consumers negotiate `store.v1` and degrade when a provider does not support an operation; moving a store into a module is a provider swap, not a consumer change |
| Testing | One conformance suite runs against the DB provider, the file provider and the fake provider; a headless binary can run the same suite without a database; a consumer is tested against a fake provider |
| Headless | Native: the file provider implements the same contract for module-owned collections; shared stores resolve remotely or report disabled |
| Security | The signed boundary is preserved: no SQL, no cross-collection reads, explicit grants, `secrets` permission for plaintext reads, audit on every write |
| Verdict | Recommended |

### Comparison

| Dimension | A: core storage API | B: per-module schema | C: capability store |
| --- | --- | --- | --- |
| Data ownership | Core schema, module rows | Module schema, core server | Provider owns, consumer sees a view |
| Database exposure | Generic record API | Scoped handle or query layer | None |
| Headless | No | No | Yes, via the file provider or a remote provider |
| Transactions | Core transaction, but consumers can span unrelated tables | Direct, within one module's schema | Atomic inside one provider |
| Cross-store joins | Possible, and dangerous | Possible inside one module | Not allowed; a provider may join its own tables or expose a query capability |
| Independent module upgrade | No | Yes | Yes |
| Rollback | Central | Per module, if the migration is reversible | Per provider, with the previous provider kept as fallback |
| Security boundary | Depends on ACL code | Weakest | Strongest |
| Effort | Low for builtins, high to secure | Medium, but blocks artifacts and headless | Medium: broker, grants, two transports, conformance suite |

## Recommendation

Adopt **Option C**.

The module-facing contract is a capability-scoped store, not a database API.
The core continues to own the shared stores it already owns, and a module owns
only state that no other module joins. Option A's generic record layer is kept
only as the private implementation of a provider; Option B's migration ledger is
kept only as the mechanism a provider uses for its own schema. This is the form
the "versioned storage API for modules" promised by
[Core, Modules and Frontend](./core-architecture.md) takes: versioned, typed and
scoped, not a reverse database.

### What a module owns

| Class | Owner | Provider | Example |
| --- | --- | --- | --- |
| Shared authentication state | Core | Core `auth` service, exposed as a capability | `users-base`, `users-ext` |
| Shared domain records | Core first, then the owning module | The module's provider after migration | `cert-store`, `acme`, `dns` |
| Node-local management records | The module | The module's provider: the database on a full node, files under the data directory on a headless node | `nginx-management` |
| Module-private configuration | The module | The module's provider | `notify`, `backup` |
| Embedded asset | The module | In-artifact, no store | `license` |

A store moves out of the core only when the module is the authority for its
lifecycle and every other reader can become a capability consumer. A core
service that still needs the records (renewal scheduling, notification
delivery, the backup archive) becomes a consumer and degrades with the module.
The exception is authentication, which must resolve a user before the module
host exists; its store stays core-owned and the module consumes it.

### Headless rule

- A builtin is not linked into a headless core. A headless node runs artifacts
  and the module host only (`cmd/agent`, `internal/runtimecore`). A builtin such
  as `nginx-management` or `cert-store` is therefore a full-core surface; a
  headless node exposes the external executors (`files`, `acme-node`,
  `dns-node`) instead.
- A module that must run headless owns its state through the file provider
  under `NGINX_UI_MODULE_DATA_DIR`; it must declare that in its manifest and
  pass the same conformance suite as the database provider.
- A shared store is reached through a remote provider or is reported as
  disabled. A headless node never silently falls back to a local database
  because it does not have one.
- The core's `users-base` store is not replicated to a headless node. A
  headless node has no local accounts and is addressed with a node credential,
  which is the existing model.

### What changes and what does not

| Changes | Does not change |
| --- | --- |
| A `storage` provider contract and a broker in the core | The module registry, routes, menus, pages and the frontend contract |
| `provides`/`capabilities` entries for collections | Hard dependency rules and mandatory modules |
| A `store.v1` contract version, separate from the manifest `api_version`, and a conformance suite | The module install and signature flow |
| A storage gateway and a `modulekit` client for artifacts | The user-facing API paths and WebSocket routes |
| Provider-side encryption and redaction | The encryption algorithm (`json[aes]`) and the core secret |
| Consumer degradation to "capability disabled" | Capability resolution order: local, remote, disabled |

## Contract

### Package layout

```text
internal/storageapi   Standard-library-only wire types, error codes and the
                      Store interface. An artifact links this package.
internal/storage      Host side: broker, provider registry, grants, local and
                      remote routing, DB provider and file provider.
internal/modulekit    Artifact side: storage client over the gateway, next to
                      the existing data-directory helpers.
internal/coremodules  Wires the broker into the module host and capability
                      resolution.
internal/modules/*    Providers and consumers of domain capabilities.
```

The split mirrors `internal/moduleio`: one small seam on the module side and the
implementation in the core, so a module package stays independent of the host.

### Wire types

```go
// Package storageapi is the storage contract shared by the core, builtin
// modules and artifact modules. It imports the standard library only, so a
// module artifact can link it without pulling in the core.
package storageapi

import (
	"context"
	"encoding/json"
)

// Collection names one set of records owned by a provider, in the form
// "<owner>/<name>", for example "cert-store/certificates".
type Collection string

// Record is one stored document. Data holds the provider's fields; Secrets
// holds fields the provider encrypted at rest and redacted unless the caller
// is allowed to read them.
type Record struct {
	ID         string          `json:"id"`
	Collection Collection      `json:"collection,omitempty"`
	Version    uint64          `json:"version"`
	Data    json.RawMessage `json:"data,omitempty"`
	Secrets json.RawMessage `json:"secrets,omitempty"`
}

type Sort struct {
	Field string `json:"field"`
	Desc  bool   `json:"desc,omitempty"`
}

type Query struct {
	Collection  Collection      `json:"collection"`
	Where       json.RawMessage `json:"where,omitempty"` // provider-defined filter, never SQL
	Sort        []Sort          `json:"sort,omitempty"`
	Cursor      string          `json:"cursor,omitempty"`
	Limit       int             `json:"limit,omitempty"`
	WithSecrets bool            `json:"with_secrets,omitempty"`
}

type Page struct {
	Records []Record `json:"records"`
	Next    string   `json:"next,omitempty"`
}

type Mutation struct {
	Collection Collection `json:"collection"`
	Op         string     `json:"op"` // put, delete
	Record     *Record    `json:"record,omitempty"`
	ID         string     `json:"id,omitempty"`
	IfVersion  *uint64    `json:"if_version,omitempty"`
}

type Request struct {
	Op          string     `json:"op"` // get, list, put, delete, batch
	ID          string     `json:"id,omitempty"` // get
	Query       *Query     `json:"query,omitempty"`
	Mutations   []Mutation `json:"mutations,omitempty"`
	Idempotency string     `json:"idempotency_key,omitempty"`
}

type Response struct {
	Record  *Record  `json:"record,omitempty"`
	Records []Record `json:"records,omitempty"`
	Next    string   `json:"next,omitempty"`
	Error   *Error   `json:"error,omitempty"`
}

type Error struct {
	// Code is one of not_found, conflict, denied, unsupported, unavailable.
	Code    string `json:"code"`
	Message string `json:"message"`
}
```

### Consumer interface

The same interface is implemented twice: in-process for a local provider and
over the gateway for an artifact. A consumer is written against the interface,
not against the transport. On the wire, `Put` and `Delete` are single-mutation
`batch` requests, so a provider has one write path.

```go
// Store is the consumer-facing boundary. The core implements it in-process for
// a local provider; modulekit.Storage implements it over the storage gateway
// for an artifact. Both implementations share these semantics, the error codes
// and the pagination rules.
type Store interface {
	Get(ctx context.Context, collection Collection, id string) (Record, error)
	List(ctx context.Context, query Query) (Page, error)
	Put(ctx context.Context, record Record) (Record, error)
	Delete(ctx context.Context, collection Collection, id string, ifVersion *uint64) error
	Batch(ctx context.Context, idempotencyKey string, mutations []Mutation) error
	// Count reports the matching records; providers without it answer
	// unsupported and consumers may fall back.
	Count(ctx context.Context, query Query) (int64, error)
}
```

### Provider interface

```go
// Caller is the identity the broker verified before it dispatched a request.
type Caller struct {
	Module  string // manifest name of the consumer
	NodeID  uint64 // selected node; zero means this core
	Secrets bool   // the consumer declared the secrets permission
}

// Provider is implemented by the core service or the module that owns one or
// more collections. It runs their migrations and answers every request.
type Provider interface {
	// Collections reports the collections this provider owns.
	Collections() []Collection
	// Operations reports supported operations (get, list, put, delete,
	// batch, watch), so a consumer can degrade instead of failing.
	Operations() []string
	// Serve handles one request. It must be safe for concurrent use. A
	// returned error is a transport failure; a semantic failure is
	// Response.Error.
	Serve(ctx context.Context, caller Caller, req Request) (Response, error)
}
```

### Broker

```go
// Broker routes a request to the provider that owns the collection. It is the
// only component that knows whether a provider is local, on a remote node or
// file-backed on a headless node.
type Broker interface {
	// Register adds a provider. Names are unique across the node.
	Register(provider Provider) error
	// Client returns a Store scoped to one consumer and the collections the
	// host granted from that consumer's manifest.
	Client(module string, granted []Collection) (Store, error)
	// Serve handles one request from an artifact storage gateway.
	Serve(ctx context.Context, caller Caller, req Request) (Response, error)
}
```

A remote provider is not a second Broker. `internal/nodemodule` already resolves
a capability to the selected node; the storage client for a remote collection
uses the same capability action and the same wire types. That keeps one routing
rule and one permission check.

### Domain capabilities

Plain record operations are the substrate, not the only surface. A capability
whose operation is not CRUD wraps the store and stays the contract a consumer
sees:

```go
// Package certificates is the certificate capability provided by cert-store.
package certificates

type Store interface {
	List(ctx context.Context, filter Filter) ([]Certificate, error)
	Get(ctx context.Context, id string) (Certificate, error)
	Put(ctx context.Context, cert Certificate) (Certificate, error)
	Delete(ctx context.Context, id string, ifVersion *uint64) error
}

// Renewal is a provider operation, not a consumer-side write: the provider
// owns the private key and the issuance pipeline.
type Renewal interface {
	Renew(ctx context.Context, id string) (IssueResult, error)
}
```

`nginx-management` can then expose a `sites` capability, `dns` a `dns` capability
and `notify` a `notify` capability without the consumer ever opening a table.

### Semantics

| Rule | Contract |
| --- | --- |
| Identity | IDs are opaque strings assigned by the provider. Numeric IDs, UUIDs and natural keys are all valid; a consumer must not parse them |
| Versioning | `Record.Version` increases on every write. `Put` uses the record's version as the optimistic guard: zero creates, non-zero updates and returns `conflict` on a stale version. `Delete` accepts the same guard |
| Count | Optional `count` operation returns the number of matching records; it is additive to `store.v1` and providers advertise it in their operations. |
| Pagination | `Next` is an opaque cursor with a stable order. The default limit is 100 and the maximum is 500; a provider must return at most the requested limit |
| Transactions | `Batch` is all-or-nothing inside one provider. There is no cross-provider transaction. A remote or file provider may answer `unsupported`, and the consumer then retries item by item with an idempotency key |
| Secrets | The provider encrypts the sensitive fields it declares with the core's `settings.CryptoSettings` key. `Data` and `Secrets` are redacted on read unless the caller has the `secrets` permission and the collection grant allows secret reads. The key never leaves the core |
| Encryption at rest | The database provider uses the existing `json[aes]` serializer semantics; the file provider encrypts the same fields before writing the document. Neither writes plaintext |
| Idempotency | `Batch` and a repeated `Put` carry an idempotency key. The provider records the last keys per consumer and returns the original result on replay |
| Audit | Every write and every secret read appends a `moduleaudit` entry with the caller module, operation, collection and record ID. Parameters and secrets are never logged |
| Events | After a committed write the broker publishes `<owner>/<name>.changed` with `{schema, collection, id, operation, version}`. `schema` is `store.v1`; `version` is the committed record version (0 for deletes and multi-record batches). Consumers ignore unknown fields and must not use an event as a transaction; a breaking payload change bumps the schema |
| Errors | `not_found`, `conflict`, `denied`, `unsupported`, `unavailable`. `denied` and `unavailable` degrade the capability; `conflict` is a retryable user-visible error |
| Version negotiation | The storage contract is versioned `store.v1`, separately from the manifest `api_version`. Fields are additive and unknown fields are ignored. A provider advertises supported operations; a consumer must degrade on `unsupported` |
| Node scoping | `Caller.NodeID` is the selected node. A request for a non-local node is routed by `nodemodule`; a provider rejects a mismatch instead of serving local data |
| Limits | Request bodies are bounded by the existing module output limit (`coremodules.MaxOutputSize`, 8 MiB); a list response is bounded by the page limit |

### Manifest and permissions

The existing manifest fields carry the storage grant; no new permission is
required.

- `permissions` must include `database` for a provider that runs SQL
  migrations and for any module that is granted a store. This is the same
  permission `api/plugins/router.go` already requires for migrations, so the
  install path is unchanged. `internal/coremodules` now enforces it: a manifest
  with a `store:` capability but without `database` is rejected at install or
  builtin registration with the collection named in the error.
- `permissions` must include `secrets` for a consumer that reads plaintext
  secrets.
- `provides` lists `store:<owner>/<name>` for each collection a provider owns,
  plus the domain capability names.
- `capabilities` lists the collections and domain capabilities a consumer needs
  at run time.
- `store:<owner>/<name>` owner and name follow the module-name grammar
  (`^[a-z0-9][a-z0-9-]{0,63}$`); any other capability name keeps the plain
  capability rules.
- `capability_scopes` pins a store grant to one side, exactly as it does for any
  other capability: `local` for a store that must stay on this core, `node` for
  a store that belongs to the selected node. `users-base` is local;
  `nginx-management` records are node-local.
- `migrations` stays provider-only. A consumer never declares a migration for
  another module's collection.

```json
{
  "name": "cert-store",
  "api_version": "builtin.v1",
  "permissions": ["http", "database"],
  "provides": ["certificates", "store:cert-store/certificates"],
  "migrations": [
    "CREATE INDEX IF NOT EXISTS idx_certs_fingerprint ON certs (fingerprint)"
  ]
}
```

```json
{
  "name": "acme",
  "permissions": ["http", "secrets"],
  "capabilities": ["certificates", "store:cert-store/certificates", "dns"],
  "dependencies": ["cert-store"]
}
```

A hard dependency means the consumer and the provider must share one node and
one set of rows. A capability grant means a reachable provider is enough. That
keeps the rule in [Module Structure](./module-structure.md): a display or
management module never depends hard on a store module.

### Paths

```text
builtin consumer
    └─ Store (in-process) ──► Broker ──► provider
                                      ├─ DB provider (full core)
                                      ├─ file provider (headless, module data dir)
                                      └─ remote provider (through nodemodule)

artifact consumer
    └─ modulekit.Storage (stdlib client)
            └─ storage gateway (loopback, signed token)
                    └─ Broker ──► provider

remote consumer (selected node)
    └─ capability action ──► node API ──► Broker on that node ──► provider
```

The artifact gateway listens on a loopback socket or a Unix socket and accepts
only a request signed with a token scoped to the module name, the granted
collections, the node and a short expiry. The token is delivered in the module
environment:

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_STORAGE_ENDPOINT` | Loopback or Unix-socket endpoint of the gateway |
| `NGINX_UI_STORAGE_TOKEN` | Short-lived access token bound to the module and its grants |
| `NGINX_UI_STORAGE_REFRESH_TOKEN` | Longer-lived token used only at `/refresh` to renew the access token |
| `NGINX_UI_STORAGE_COLLECTIONS` | Comma-separated granted collections |

A module without `database` in its manifest does not receive these variables. A long-lived worker exchanges the refresh token at `/refresh` for a new access token; `modulekit.Storage` does this automatically once on a 401.

### Failure and degradation

| Condition | Behavior |
| --- | --- |
| Local provider disabled or uninstalled | Resolve a remote provider; if none, the capability is disabled and the page shows the advisory banner |
| Remote provider unreachable | The capability is disabled; there is no local database fallback |
| Consumer lacks a grant | `denied`; the module reports the capability as missing |
| Migration fails during install | The install fails, the previous module version stays active and the provider keeps the old schema |
| Provider does not support `batch` | The consumer retries item by item under the idempotency key |
| Encryption key unavailable | The provider refuses secret reads with `unavailable`; it never returns ciphertext as plaintext |
| Headless node without a provider for a shared store | `unavailable`; the feature is disabled, not emulated with a local file |

### Consuming change events

The host forwards every committed write as `<owner>/<name>.changed` on the
WebSocket event bus. Consumers subscribe to a collection or use the `*.changed`
pattern:

```ts
const bus = useWebSocketEventBusStore()
const id = bus.subscribe<StorageChangeEvent>('*.changed', (event) => {
  if (event.schema !== 'store.v1') return
  void reloadCollection(event.collection) // re-read; do not trust event.id
})
onBeforeUnmount(() => bus.unsubscribe(id))
```

The payload is `{schema, collection, id, operation, version}`. Treat events as
refresh hints: a deleted record is gone, a put may already be superseded, and a
batch of writes can arrive out of order. The module manager uses this to refresh
its storage card when a provider writes.

## Migration plan

### Rules

1. The provider comes before the consumer. A store is never moved into a module
   that does not yet implement the full contract.
2. Adapter first: the existing core service becomes the provider behind the new
   interface, so consumers can switch while the tables stay in place.
3. Migrations are additive. No column or table is dropped in the same release
   that introduces the provider.
4. Dual-write for one release, then dual-read, then a single read path. A
   provider flag switches the read path back without a rollback deployment.
5. The old core path stays compiled as a fallback provider until the new
   provider has passed one full release.
6. Every phase ends with the shared conformance suite green for the DB provider
   and the file provider, and with the agent dependency guard green.
7. Every phase starts with a database backup and a tested restore, because
   provider migrations are part of the backup.

### Ordering

| Phase | Store | Steps | Main risk | Rollback |
| --- | --- | --- | --- | --- |
| 0 | Contract and broker | Add `storageapi`, the broker, the DB provider adapter, the file provider, the artifact gateway and the conformance suite; wire the broker into `coremodules`. No data moves | Contract churn while consumers do not exist yet | Remove the broker; no data changed |
| 1 | `notify`, `backup`, `license` | Notify owns `notify/notifications` and `notify/channels`; backup owns `backup/auto_backup`; license serves `license/components` from its embedded asset | Notification and backup services still live in the core; backup restore runs during setup before modules load | Keep the core tables and the embedded license copy; switch the read path back with the provider flag |
| 2 | `cert-store` | The certificate capability first, then the record store; the core renewal scheduler becomes a consumer; the module owns `cert-store/certificates` | Renewal ordering, `IssueNodeID`/`SyncNodeIds`, ARI, certificate-usage queries across sites and streams | Keep `model.Cert` and `internal/cert` as the provider; never drop columns |
| 3 | `acme`, `dns` | `acme/accounts`, `acme/dns_credentials`, `dns/domains`; the issuance pipeline consumes the capabilities; encryption stays in the core | Secret migration, account key rotation, EAB, credentials crossing a node boundary | Dual-read; keep the encrypted columns until both providers agree |
| 4 | `nginx-management` | Sites, streams, snippets, access lists, ingresses, upstreams, config backups and health-alert state; add `sites`/`streams` capabilities for `cert-store` and `dns` | Largest schema and the most cross-references; namespace scoping; cascade deletes; sync to nodes | Keep the tables; the module can be disabled and the core fallback provider reads them |
| 5 | `users-base` | Adapter only: the core stays the provider; the module consumes the `auth` capability; `users-ext` consumes the same | Auth runs before modules; session invalidation; MFA version; bans | None needed: no data moves; the adapter is additive |

### Stores at a glance

| Store | Collections | Order | Main risk | Rollback |
| --- | --- | --- | --- | --- |
| `notify` | `notify/notifications`, `notify/channels` | 1 | The delivery service still lives in the core and must read through the provider | Keep the tables; select the core provider with the flag |
| `backup` | `backup/auto_backup` | 1 | Restore runs during setup, before the module host exists | Keep the table until the setup path is proven |
| `license` | Embedded asset, no collection | 1 | Packaging only: the asset must ship with the module | Keep the embedded copy in the core for one release |
| `cert-store` | `cert-store/certificates` | 2 | Renewal ordering and the node handover (`IssueNodeID`, `SyncNodeIds`) | Keep `model.Cert` and `internal/cert` as the fallback provider |
| `acme` | `acme/accounts` | 3 | Account key rotation and EAB; the key material is a secret | Dual-read the encrypted columns until both providers agree |
| `dns` | `acme/dns_credentials`, `dns/domains` | 3 | Credentials crossing a node boundary; DDNS state inside `DnsDomain` | Dual-read the encrypted columns |
| `nginx-management` | `sites`, `streams`, `site-configs`, `config-backups`, `access-lists`, `ingresses`, `upstream-configs`, `site-health-alert-states` | 4 | The largest schema and the most cross-references | Keep the tables; disable the module and let the fallback provider read them |
| `users-base` | `core/users`, `core/auth-tokens`, `core/passkeys`, `core/bans` | 5 | Authentication runs before the module host | None: adapter only, no data moves |

### Phase 0: contract and broker

- Add `internal/storageapi` with the standard-library-only types, error codes
  and the `Store` interface.
- Add `internal/storage` with the `Broker`, the provider registry, the grant
  parser, the DB provider adapter over the existing tables and the file
  provider over `NGINX_UI_MODULE_DATA_DIR`.
- Extend the migration ledger to providers that are not third-party plugins:
  the host runs a provider's declared migrations at install and on a contract
  version change, with the same checksum and `applied_at` record.
- Add `modulekit.Storage` and the loopback gateway. The gateway verifies the
  token, resolves the module and the grants, and forwards to the broker.
- Add the conformance suite: identity, version, conflict, pagination, batch
  atomicity, secret redaction, idempotency, denied grants and unavailable
  providers. It runs against the DB provider, the file provider and the fake
  provider.
- Register no collections and change no manifest. The suite runs against a test
  collection.
- Done when a builtin and an artifact round-trip a test collection on a full
  core, the file provider passes the same suite on a headless node, and
  `.github/scripts/check-agent-deps.sh` still passes.

### Phase 1: notify, backup, license

- `notify`: collections `notify/notifications` and `notify/external`. The
  external channel `Config` stays encrypted (`ExternalNotify.Config` is already
  `json[aes]`). The delivery services stay in the core in this phase and read
  through the provider; moving them is a follow-up.
- `backup`: collection `backup/auto-backups`. The S3 credentials
  (`AutoBackup.S3AccessKeyID`, `S3SecretAccessKey`) stay encrypted and are
  redacted on read. The archive service stays in the core and consumes the
  provider. Restore's setup route runs before the module host, so the module
  must keep a setup-safe read path or the core keeps the table until restore is
  proven.
- `license`: the `licenses.xz` asset moves into `internal/modules/license` (or
  the module artifact). There is no table, so the migration is packaging plus a
  read-only provider. While `license` stays a builtin it is a full-core surface
  like the other builtins; shipping it as an artifact is what makes the
  capability available on a headless node, because the asset ships with the
  module.
- Ordering: these three run in parallel after phase 0. They are the smallest
  stores, have no cross-module joins and exercise the file provider, secret
  redaction and the artifact gateway.
- Risks: the core services that still read the tables; the backup setup path;
  the encrypted fields already being migrated by
  `internal/migrate/8.encrypt_sensitive_json_fields.go`, which must not run
  twice on the same value.
- Rollback: keep the tables and the embedded asset; the provider flag selects
  the core provider; the additive migration leaves the old columns populated.

### Phase 2: cert-store

- Collections: `cert-store/certificates`. `Cert.Resource` holds the private key
  and the certificate material and stays a provider-encrypted secret;
  `SSLCertificateKeyPath` remains a path, not a secret.
- Steps: define the `certificates` domain capability over the existing
  `internal/cert` service; make that service the provider; switch
  `internal/modules/certstore` to the capability; then move the provider into
  `internal/modules/certstore` and have the core call it.
- The core renewal and ARI scheduler becomes a consumer: it asks the provider
  for candidates and calls `certificates.renew`. Moving the scheduler itself
  into `cert-store` is a later step and is not required for the store move.
- Certificate usage (which sites and streams reference a certificate) reads
  `sites`/`streams`; those stay provider-owned in phase 4. Until then, the
  `cert-store` provider calls the core site and stream services directly, and
  switches to the `sites`/`streams` capabilities in phase 4.
- Risks: renewal runs at boot and in cron; `IssueNodeID`, `SyncNodeIds` and the
  node handover described in [Core, Modules and Frontend](./core-architecture.md);
  the certificate path invariants; the many core callers of `model.Cert`.
- Rollback: keep `model.Cert` and `internal/cert` as a fallback provider; the
  provider flag switches reads back; no column is dropped.

### Phase 3: acme and dns

- Collections: `acme/accounts`, `dns/credentials`, `dns/domains`.
  `AcmeUser.Key`, `AcmeUser.EABHMACKey` and `DnsCredential.Config` are provider
  secrets and are redacted by default.
- Steps: add the providers in `internal/modules/acme` and `internal/modules/dns`;
  move the records after the capability is stable; make the core issuance
  pipeline consume `acme` and `dns`; keep the encryption key in the core.
- The certificate record provider is now core-owned (`internal/certstore`) and
  registered during core bootstrap, so `acme` no longer declares a hard
  dependency on `cert-store`; the store module can be removed alone. DNS
  credentials are reachable remotely, so `dns` access is a capability
  dependency.
- Risks: account key rotation, EAB registration, startup registration,
  credentials crossing a node boundary (the `secrets` permission and
  `moduleaudit` cover it), and the DDNS state stored inside `DnsDomain`.
- Rollback: dual-read the encrypted columns; keep the old tables; do not run
  key rotation until both providers agree on the same key material.

### Phase 4: nginx-management

- Collections: `nginx-management/sites`, `/streams`, `/site-configs`,
  `/config-backups`, `/access-lists`, `/ingresses`, `/upstream-configs`,
  `/site-health-alert-states`. Config backup content is the only large text
  payload; it is not a secret but is size-bounded.
- Steps: make the module provider own the tables; keep the file orchestration
  through the `files` capability; add `sites` and `streams` capabilities so
  `cert-store` and `dns` can resolve references without a join.
- `Namespace` scoping and the node sync fields stay in the records; the
  provider applies the same namespace filter it applies today.
- Risks: the largest schema; cross-references to certificates, DNS domains and
  nodes; cascade deletes; the sync-to-node path; the frontend contract must not
  change.
- Rollback: keep the tables; disable the module and let the core fallback
  provider read them; do not drop records on uninstall.

### Phase 5: users-base

- The store stays in the core. This phase is an adapter, not a data move.
- Collections: `core/users`, `core/auth-tokens`, `core/passkeys`, `core/bans`.
  The session cache stays in `internal/user` and is not a provider.
- Steps: expose the `auth` provider from the core service; make the
  `users-base` API consume it; make `users-ext` consume the same provider
  through its hard dependency. Authentication middleware keeps calling the core
  service directly, because it runs before the module host.
- Risks: authentication before module resolution; session invalidation and
  short tokens; `MFAVersion`; OTP secrets and recovery codes (`json[aes]`);
  bans; user deletion cascades.
- Rollback: none required. The adapter is additive and no data moves.

### Cross-phase risks

| Risk | Mitigation |
| --- | --- |
| A provider migration corrupts a table | Additive migrations, a backup before each phase, and a tested restore |
| A consumer reads stale data after a provider switch | Dual-write for one release, then dual-read, then a single read path with a flag |
| A remote provider becomes unreachable | Capability resolution degrades to disabled; no local fallback to the database |
| Secrets appear in logs or on the wire in plaintext | Redaction by default, `secrets` permission, `moduleaudit` without parameters, TLS or the signed node contract in transit |
| A headless node tries to use a shared store | `unavailable`; the page reports the missing capability |
| An artifact forges another module's identity | The gateway token is scoped to the module name and the grants, and the host verifies it |
| A backup restores an older schema | The restore runs the provider migrations for the stored schema version before serving |
| The uninstall of a provider destroys data | Uninstall keeps the records unless the operator explicitly removes them |

## Implementation status

Phase 0 (contract foundation):

| Area | Status |
| --- | --- |
| `internal/storageapi` | Done. Version `store.v1`, wire types, error codes, `Store`/`Provider`/`Broker` interfaces, page-limit normalization; standard library only |
| `internal/storage` broker | Done. Provider registry by collection, module grants, secrets grant, request routing, operation support checks and `moduleaudit` entries for writes and secret reads |
| In-memory provider | Done. Versions and optimistic guards, opaque-cursor pagination, secret redaction, atomic batches, idempotent replay and multi-provider batch rejection; used by the conformance tests |
| Conformance tests | Done. `internal/storage/storage_test.go` covers CRUD/versioning, denial, unknown collections, pagination, redaction, batch atomicity, idempotency and cross-provider batches |
| Signed gateway and artifact client | Done. `internal/storage.Gateway` serves `POST /request` on a loopback listener with an HMAC token scoped to module, collections, node, secrets and expiry; `modulekit.Storage`/`StorageFromEnv` implement the same `Store` semantics for artifacts, including Unix sockets. The gateway and client are covered by end-to-end tests |
| Host environment injection | Done. `internal/storagehost.Manager` is shared by the full core and the headless agent. A module with the `database` permission and `store:` grants receives `NGINX_UI_STORAGE_ENDPOINT`, `NGINX_UI_STORAGE_TOKEN` and `NGINX_UI_STORAGE_COLLECTIONS`; the broker records the grants when the token is issued |
| Headless provider registration | Done. The agent registers a file provider for every installed and enabled module that declares `provides: store:<owner>/<name>` with the `database` permission, rooted at its module data directory; disabling or uninstalling unregisters it and the data stays on disk |
| Manifest grant parsing and validation | Done. `validateManifest` accepts `store:<owner>/<name>` in `capabilities`/`provides` only when the manifest also declares the `database` permission, and rejects a malformed owner or collection; `GrantsFromManifest`/`ProvidedCollections` parse the grants and require the same permission, while `secrets` maps to `GrantsSecrets` |
| Default broker registry | Done. `storage.DefaultBroker`/`RegisterProvider` is the process-wide broker used by the gateway; providers can be registered by the host or a module |
| File provider | Done. `internal/storage/fileprovider` keeps `<root>/<owner>/<name>/<id>.json`, seals secret fields with AES-256-GCM under a 0600 `.storage-key`, implements versions, opaque-cursor pagination, rollback batches and persisted idempotency under `.idempotency`. The headless agent registers it for provider modules |
| Database provider | Done. `internal/storage/dbprovider` stores opaque documents in the `storage_records` table (`model.StorageRecord`, auto-migrated), encrypts the secrets column with `json[aes]`, uses conditional updates for versions, cursor pagination and rollback transactions for batches. Per-domain pilots use direct providers over their existing tables; the generic adapter remains for artifacts and modules without a domain provider. Idempotency keys persist in the `storage_idempotency` table |
| Token lifetime | Done. Access tokens live 24 hours; a 30-day refresh token is issued in the same environment, `/refresh` mints a new access token, and `modulekit.Storage` retries once after a 401 |
| Events | Done. After a committed write the broker publishes `<owner>/<name>.changed` with `{schema: "store.v1", collection, id, operation, version}` on the host event bus; a failed operation publishes nothing |
| Encryption at rest | DB provider uses the `json[aes]` serializer; the file provider uses AES-256-GCM; the in-memory provider is test-only and stores plaintext |
| Secret-read audit | Done. A secret read by a caller with the `secrets` grant appends `store.secrets <collection>` to `moduleaudit`; parameters and secrets are never logged |
| Idempotency persistence | Done. The DB provider records batch keys in `storage_idempotency`; the file provider writes one key file under `.idempotency`. A replay after a restart returns success without applying the mutations again |
| Observability | Done. `GET /api/modules/storage` returns the broker snapshot: registered collections and operations, grants (with the secrets flag), grants without a provider and whether the change publisher is installed. The module manager shows it in a Module Storage card |
| Pilot: users-base | Partial. `internal/modules/usersbase/store` exposes `users-base/users` with get/list/count and a profile-only put (name, status, mfa_required, language); credential material (password hash, OTP secret, recovery codes) is never part of the record and survives updates. The mandatory module lifecycle registers it; the user list/get API and the current-user profile/language endpoints use it, falling back to GORM before registration. Account creation, passwords, 2FA and session mutations keep the user service |
| Pilot: DNS domains | Partial. `internal/modules/dns/store` exposes `dns/domains` read-only (get/list/count) with description and domain-term filters (including the punycode expansion); the joined credential configuration is Secrets behind the secrets grant. The dns module lifecycle registers it; the domain list/get API reads through it with the preloaded credential and read-only redaction, falling back to GORM before registration. `DnsDomain` gained a `version` column and the provider supports versioned puts and deletes; the domain create/update/delete API and the DDNS configuration save/clear paths now use it (normalization, credential checks and uniqueness stay in the handler), while DNS record operations on the provider APIs stay in the module |
| Pilot: DNS credentials | Partial. `internal/modules/acme/store` also exposes `acme/dns_credentials` read-only (get/list/count) with name/provider/provider_code filters; the provider configuration is Secrets behind the secrets grant. The acme module lifecycle registers it and the credential list/get API reads through it, falling back to GORM before registration. Domain records and credential mutations stay in the existing modules |
| Pilot: ACME accounts | Partial. `internal/modules/acme/store` exposes `acme/accounts` read-only (get/list/count) with name/email filters; the account key and EAB HMAC secret are Secrets behind the secrets grant. The acme module lifecycle registers it and the account list/get API reads through it, falling back to GORM before registration. Registration, rotation and issuance stay in the module |
| Pilot: certificates | Partial. `internal/modules/certstore/store` exposes `cert-store/certificates` read-only (get/list/count) with name/domain filters, an explicit ID set for runtime-node scoping, and the certificate material in Secrets behind the secrets grant. The module lifecycle registers it; the certificate list/get API reads through it and falls back to GORM only before registration. `Cert` gained a `version` column and the provider supports versioned puts; issuance success/failure, the auto-renew schedule, expiry-notification state, the issuance log, the draft find/create/refresh and the certificate-deployment issue state now update through it (one retry on conflict); the node-origin assignment, the post-issuance file write-back, the ingress renewal-flag reconciliation and the stale-pending sweep (per matching record) also use it, while the remaining bulk writes stay in the existing services |
| Pilot: license | Partial. `internal/modules/license/store` serves the embedded open-source inventory as `license/components` (get/list/count, scope filter) with no database; the module lifecycle registers it and the license API reads through it, falling back to the embedded reader only before registration. Writes are unsupported |
| Pilot: auto backup | Partial. `internal/modules/backup/store` exposes `backup/auto_backup` read-only (get/list/count with name/type/enabled/storage/status filters); S3 credentials are Secrets gated by the secrets grant. The module lifecycle registers it; the list/get/create/modify/delete API uses it with the cosy page shape and versioned writes (the `version` column was added), validating before the write and reconciling cron after it. The cron runner stays on GORM for now |
| Pilot: notifications | Partial. `internal/modules/notify/store` exposes `notify/notifications` over the existing `notifications` table (get/list/put/delete, newest-first cursor, type filter, immutable records). The kernel bootstrap registers the provider, core notification writes go through the contract, and the notify module lifecycle registers on enable and unregisters on disable; writes report `disabled` while it is off. The API get/delete/list/destroy-all paths use the contract (list uses the optional `count` operation; the auto-increment reset stays a local detail). External notification channels (`notify/channels`) now have a read-only provider: list/get/count, configuration exposed through Secrets and only readable with the secrets grant; the API read paths and the delivery loop use the provider (falling back only before bootstrap). `ExternalNotify` gained a `version` column, the provider supports versioned put/delete, and the API create/modify/delete paths use it (validation runs in the handler); the channel records now move entirely through the contract |

### Node database work

The per-node database migration is a separate effort from `store.v1`: it moves
node-local records into a database owned by the node, while `store.v1` is the
module-facing contract for records a module shares. The broker and provider work
above is unaffected, and the controller database is not the node database.

| Phase | Status |
| --- | --- |
| 0 Ownership, schema, rollback and operations | Done. [Ownership contract](./node-db-ownership.md), [Schema Snapshot (Phase 0)](./node-db-schema-snapshot.md) with SHA-256 `e4bd7b607cec36eaf02854c25305fd82855b06fe1d78b482df52645068413f55`, [Rollback runbook](./node-db-rollback.md) and [Operations](./node-db-operations.md) |
| 1 `internal/nodedb` foundation | Done. Pure-Go SQLite, one database per node key, ordered per-module migrations with a checksum ledger, writer transactions, `VACUUM INTO` backups with a manifest and AES-256-GCM sealed values. Verified with `GOWORK=off go build ./...`, a CGO-free `CGO_ENABLED=0 go build ./internal/nodedb`, `GOWORK=off go test -tags=unembed -race -count=1 ./internal/nodedb/...` (24 tests, also `-count=3`), clean `go vet`/`gofmt` and 75.9% coverage |
| 2-4 Shards and migration tooling | Partial. `internal/nodedb/nginxshard` (module `nginx-management`, v1-v4: sites, streams, access lists, upstream configs) and `internal/nodedb/certshard` (module `cert-store`, v1-v2: certificates, cert files, sealed material) provide stores, `storageapi.Provider` implementations (not yet registered with the controller broker) and idempotent import/verify; the `node-db-export/v1` export/import/verify-import tooling is landed. The controller adapters still route to the controller tables, the read-only transition is pending, and task dispatch, retry and offline handling are pending. `nginx-management` stays adapter-only under `store.v1`: the node database is its persistence, not a broker collection. See the [migration plan](./node-db-migration-plan.md) status table and known gaps |
| 5 Cutover and cleanup | Pending. The controller table read-only window, table removal and the under-30-minute rollback drill follow the [migration plan](./node-db-migration-plan.md) and the [rollback runbook](./node-db-rollback.md) |

### Adapter-only modules

`nginx-management` is config-file driven: sites, streams, upstreams, snippets,
templates and access lists are parsed from NGINX files, not stored as module
records. Its Phase 3 step stays an **adapter**: the module consumes the core
capabilities and the file tree; it does not register a storage provider or a
collection. A store whose source of truth is a file tree keeps its parser and
does not move behind the contract; the contract is for module-owned records.

Next step: the pilots are in place; the remaining work is the per-store write
gaps listed in the adoption guide (DNS record operations are remote API calls,
nginx-management stays adapter-only) and an event-consumer example.

## Open questions

1. Should the generic collection layer be available to third-party artifacts,
   or only to builtins, with third parties restricted to domain capabilities?
2. Should store access reuse the existing `database` permission, or add an
   explicit `storage` permission with a scope such as
   `storage:cert-store/certificates`? This page assumes `database` to avoid a
   manifest schema change.
3. Where does the encryption key live for a remote provider? The core key today
   is `settings.CryptoSettings`. A remote provider that owns another node's
   records needs a shared key or a re-encryption step, and neither exists yet.
4. How are cross-store references resolved without joins: a provider-side
   `usage` operation, a consumer-side reference index, or a read-through
   capability? The certificate-usage and site-to-certificate paths decide this.
5. What is the uninstall and disable policy for provider data? The module data
   directory is removed on uninstall; the core tables are not. A provider that
   moves to a module needs an explicit "keep data" answer.
6. How does backup and restore handle a provider that owns tables and a
   provider that owns files? The backup archive format and the restore order
   need a schema-version field per provider.
7. Does a headless node ever use SQLite for a module-owned collection, or is
   JSON under the data directory the only local provider? The agent size guard
   makes SQLite unattractive, but a large collection may need an index.
8. Which node owns a shared record, and what is the conflict rule? The
   `IssueNodeID` and `SyncNodeIds` fields are the precedent, but a generic
   ownership field does not exist.
9. How is the contract versioned after `store.v1`, and what is the minimum
   provider version a consumer accepts? The manifest has `api_version` for the
   module, not for a collection.
10. Should a third-party module be allowed to provide a store for other
    modules? It is the largest supply-chain risk in the design.
11. Where does the conformance suite live: a package every provider must import
    in tests, or an install-time check the host runs against a provider?
12. Does `settings` need the contract for the module settings it persists, or
    does it stay a configuration-file store outside the database contract?

13. Resolved: a long-lived worker uses the 30-day refresh token delivered in
    its environment; `/refresh` mints a new 24-hour access token and the client
    retries once on a 401.

## References

- [Module Structure](./module-structure.md): mandatory modules, capability
  dependencies, capability resolution and the store inventory.
- [Core, Modules and Frontend](./core-architecture.md): the storage status quo,
  the promised versioned storage API, the headless profile and the known gaps.
- [Module Development](./module-development.md): manifest fields, permissions,
  migrations, the module data directory and the runtime protocols.
- `internal/storageapi`, `internal/storage`, `internal/modulekit`,
  `internal/moduleio`.
- `internal/coremodules` and `internal/nodemodule`: the host, permissions,
  capability resolution and remote dispatch.
- `api/plugins/router.go` and `internal/migrate`: the migration ledger and the
  core migration framework.
- `internal/crypto` and `internal/migrate/8.encrypt_sensitive_json_fields.go`:
  the `json[aes]` serializer and the existing encryption at rest.
- `internal/agent`, `cmd/agent`, `internal/runtimecore` and
  `.github/scripts/check-agent-deps.sh`: the headless profile and its
  dependency guard.
