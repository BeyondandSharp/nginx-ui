# Node Database Schema Snapshot (Phase 0)

> Status: frozen Phase 0 reference. This page records the controller schema that
> the per-node migration copies: the exact columns, declared SQLite types,
> indexes and foreign keys of `sites`, `streams`, `access_lists`,
> `upstream_configs`, `site_configs` and `certs` as they exist in
> `model/*.go` today, plus the SHA-256 of a canonical listing so that a later
> change is detectable. It implements the "freeze the current controller schema
> snapshot" Phase 0 item of the
> [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md).

## What this snapshot freezes

The snapshot covers the six tables the migration moves into the node database:
`sites`, `streams`, `access_lists`, `upstream_configs`, `site_configs`
and `certs`. They are the tables owned by `model.Site`, `model.Stream`,
`model.AccessList`, `model.UpstreamConfig`, `model.SiteConfig` and
`model.Cert`, all of which are registered in `model.GenerateAllModel()`
(`model/model.go`) and created by GORM `AutoMigrate`.

Two related groups are intentionally outside the frozen block:

- **Snippets have no table.** `model.GenerateAllModel()` contains no snippet
  model; snippets are files in the nginx configuration tree parsed by
  `internal/snippet`. They are node-owned by file and are not part of the node
  database (Decision D4 in [Ownership](./node-db-ownership.md)).
- **The referenced controller tables** `namespaces`, `dns_credentials` and
  `acme_users` stay on the controller. `sites` and `streams` have a foreign
  key to `namespaces`, and `certs` has foreign keys to `dns_credentials`
  and `acme_users`; those constraints are why the referenced tables appear in
  the generated DDL, but their columns are not frozen here.

The canonical listing is generated from the **current model code**, not from a
sample database. The repository's `resources/demo/demo.db` predates several
migrations (it still has `sites.env_group_id` and an obsolete `certs.domain`
column) and must not be used as the source of this snapshot.

## How the listing was produced

| Fact | Value |
| --- | --- |
| Branch | `core-unification` |
| Commit at snapshot time | `f50f7859ed769f5f5660c7b27a29a3051bbf579d` |
| Snapshot date | 2026-11-11 |
| Generator | A scratch Go program that opens an empty SQLite database with `gorm.io/driver/sqlite v1.6.0`, runs `AutoMigrate` on the six models, then reads `PRAGMA table_info`, `PRAGMA index_list`, `PRAGMA index_info` and `PRAGMA foreign_key_list` |
| Normalization | One line per table, column, index and foreign key; tables in alphabetical order; columns in `cid` order; indexes by name; foreign keys by `id` |
| SHA-256 | `e4bd7b607cec36eaf02854c25305fd82855b06fe1d78b482df52645068413f55` |

The generator is reproduced in the appendix. The Type names in the listing are
the declared SQLite types SQLite reports through `PRAGMA table_info`; see
[Type mapping](#type-mapping) for the Go-to-SQLite rules behind them.

## Canonical schema listing

<!-- canonical-schema-begin -->
```text
table access_lists
column access_lists.id INTEGER pk
column access_lists.created_at datetime
column access_lists.updated_at datetime
column access_lists.deleted_at datetime
column access_lists.name TEXT not null
column access_lists.slug TEXT not null
column access_lists.rules TEXT
column access_lists.fallback TEXT default "deny"
index access_lists.idx_access_lists_deleted_at (deleted_at)
index access_lists.idx_access_lists_slug (slug) unique
table certs
column certs.id INTEGER pk
column certs.created_at datetime
column certs.updated_at datetime
column certs.deleted_at datetime
column certs.name TEXT
column certs.domains TEXT
column certs.filename TEXT
column certs.ssl_certificate_path TEXT
column certs.ssl_certificate_key_path TEXT
column certs.fingerprint TEXT
column certs.auto_cert INTEGER
column certs.challenge_method TEXT
column certs.profile TEXT
column certs.dns_credential_id INTEGER
column certs.acme_user_id INTEGER
column certs.key_type TEXT
column certs.log TEXT
column certs.resource TEXT
column certs.sync_node_ids TEXT
column certs.issue_node_id INTEGER
column certs.must_staple numeric
column certs.lego_disable_cname_support numeric
column certs.disable_authoritative_ns_propagation numeric
column certs.enable_common_name numeric
column certs.revoke_old numeric
column certs.self_signed_config TEXT
column certs.last_auto_renew_at datetime
column certs.last_auto_renew_error TEXT
column certs.next_auto_renew_at datetime
column certs.last_renewal_info_check_at datetime
column certs.auto_renew_schedule_fingerprint TEXT
column certs.last_expiry_notify_at datetime
column certs.last_expiry_notify_not_after datetime
column certs.last_expiry_notify_stage TEXT
column certs.last_deployment_issue_hash TEXT
column certs.last_deployment_issue_notify_at datetime
column certs.status TEXT
column certs.last_error TEXT
column certs.last_attempt_at datetime
column certs.version INTEGER not null default 1
index certs.idx_certs_deleted_at (deleted_at)
index certs.idx_certs_fingerprint (fingerprint)
index certs.idx_certs_issue_node_id (issue_node_id)
foreign_key certs.acme_user_id -> acme_users.id on_update=NO ACTION on_delete=NO ACTION
foreign_key certs.dns_credential_id -> dns_credentials.id on_update=NO ACTION on_delete=NO ACTION
table site_configs
column site_configs.id INTEGER pk
column site_configs.created_at datetime
column site_configs.updated_at datetime
column site_configs.deleted_at datetime
column site_configs.site_key TEXT
column site_configs.site_name TEXT
column site_configs.site_id INTEGER
column site_configs.site_index INTEGER
column site_configs.host TEXT
column site_configs.port INTEGER
column site_configs.scheme TEXT default "http"
column site_configs.display_url TEXT
column site_configs.custom_order INTEGER default 0
column site_configs.health_check_enabled numeric
column site_configs.check_interval INTEGER default 300
column site_configs.timeout INTEGER default 10
column site_configs.user_agent TEXT default "Nginx-UI Site Checker/1.0"
column site_configs.max_redirects INTEGER default 3
column site_configs.follow_redirects numeric default true
column site_configs.check_favicon numeric default true
column site_configs.health_check_config TEXT
column site_configs.health_check_alert TEXT
index site_configs.idx_site_configs_deleted_at (deleted_at)
index site_configs.idx_site_configs_host (host)
index site_configs.idx_site_configs_port (port)
index site_configs.idx_site_configs_site_id (site_id)
index site_configs.idx_site_configs_site_index (site_index)
index site_configs.idx_site_configs_site_key (site_key)
index site_configs.idx_site_configs_site_name (site_name)
table sites
column sites.id INTEGER pk
column sites.created_at datetime
column sites.updated_at datetime
column sites.deleted_at datetime
column sites.path TEXT
column sites.description TEXT
column sites.advanced numeric
column sites.namespace_id INTEGER
column sites.sync_node_ids TEXT
column sites.remote_enabled numeric
column sites.dns_records TEXT
column sites.dns_domain_id INTEGER
column sites.dns_record_id TEXT
column sites.dns_record_name TEXT
column sites.dns_record_type TEXT
column sites.dns_record_exists numeric
column sites.managed_by TEXT
index sites.idx_sites_deleted_at (deleted_at)
index sites.idx_sites_managed_by (managed_by)
index sites.idx_sites_path (path) unique
foreign_key sites.namespace_id -> namespaces.id on_update=NO ACTION on_delete=NO ACTION
table streams
column streams.id INTEGER pk
column streams.created_at datetime
column streams.updated_at datetime
column streams.deleted_at datetime
column streams.path TEXT
column streams.advanced numeric
column streams.namespace_id INTEGER
column streams.sync_node_ids TEXT
column streams.remote_enabled numeric
index streams.idx_streams_deleted_at (deleted_at)
index streams.idx_streams_path (path) unique
foreign_key streams.namespace_id -> namespaces.id on_update=NO ACTION on_delete=NO ACTION
table upstream_configs
column upstream_configs.id INTEGER pk
column upstream_configs.created_at datetime
column upstream_configs.updated_at datetime
column upstream_configs.deleted_at datetime
column upstream_configs.socket TEXT
column upstream_configs.enabled numeric
index upstream_configs.idx_upstream_configs_deleted_at (deleted_at)
index upstream_configs.idx_upstream_configs_socket (socket) unique
```
<!-- canonical-schema-end -->

The SHA-256 above is computed over exactly the listing between the two
`canonical-schema` markers, without the fence lines. Reproduce it from the
repository root:

```bash
awk '/^<!-- canonical-schema-begin -->$/{f=1;next} /^<!-- canonical-schema-end -->$/{f=0} f' \
  docs/guide/node-db-schema-snapshot.md | sed '1d;$d' | sha256sum
```

Expected output:

```text
e4bd7b607cec36eaf02854c25305fd82855b06fe1d78b482df52645068413f55  -
```

A different hash means the current schema and this page disagree. Follow
[Drift detection](#drift-detection) before merging the change.

### Reading the listing

| Line form | Meaning |
| --- | --- |
| `table <name>` | Start of one table block |
| `column <table>.<column> <TYPE>` | One column with its declared SQLite type |
| `... not null` | The column is declared `NOT NULL` |
| `... default <value>` | The column default exactly as SQLite reports it; a string default is quoted with double quotes |
| `... pk` | Part of the primary key |
| `index <table>.<index> (<columns>)` | One index; ` unique` marks a unique index, ` partial` a partial index |
| `foreign_key <table>.<from> -> <ref>.<to> on_update=... on_delete=...` | One foreign-key constraint |

## Shared columns

Every table in the snapshot embeds `model.Model` (`model/model.go`), which
contributes four columns:

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `id` | `Model.ID` | `uint64` | `integer` | `gorm:"primary_key"`; `INTEGER PRIMARY KEY AUTOINCREMENT` |
| `created_at` | `Model.CreatedAt` | `time.Time` | `datetime` | Managed by GORM |
| `updated_at` | `Model.UpdatedAt` | `time.Time` | `datetime` | Managed by GORM |
| `deleted_at` | `Model.DeletedAt` | `*gorm.DeletedAt` | `datetime` | `gorm:"index"`; soft delete, every table has `idx_<table>_deleted_at` |

The tables below list only their own columns. The soft-delete index is repeated
in each index table for completeness.

## `sites`

Owned by `nginx-management-node` after Phase 2; `model.Site` in
`model/site.go`.

### Columns

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `path` | `Path` | `string` | `text` | `gorm:"uniqueIndex"` |
| `description` | `Description` | `string` | `text` | — |
| `advanced` | `Advanced` | `bool` | `numeric` | — |
| `namespace_id` | `NamespaceID` | `uint64` | `integer` | `cosy:"batch"`; foreign key to `namespaces.id` |
| — | `Namespace` | `*Namespace` | — | Relation only, not a column |
| `sync_node_ids` | `SyncNodeIDs` | `[]uint64` | `text` | `gorm:"serializer:json"` |
| `remote_enabled` | `RemoteEnabled` | `bool` | `numeric` | — |
| `dns_records` | `DNSRecords` | `[]SiteDNSRecord` | `text` | `gorm:"serializer:json"` |
| `dns_domain_id` | `DNSDomainID` | `*int` | `integer` | Legacy single-record field |
| `dns_record_id` | `DNSRecordID` | `*string` | `text` | Legacy single-record field |
| `dns_record_name` | `DNSRecordName` | `*string` | `text` | Legacy single-record field |
| `dns_record_type` | `DNSRecordType` | `*string` | `text` | Legacy single-record field |
| `dns_record_exists` | `DNSRecordExists` | `*bool` | `numeric` | Legacy single-record field |
| `managed_by` | `ManagedBy` | `string` | `text` | `gorm:"index"`; `ingress:<name>` for generated sites |

### Indexes

| Index | Definition | Source |
| --- | --- | --- |
| `idx_sites_deleted_at` | `(deleted_at)` | `Model.DeletedAt` |
| `idx_sites_path` | `UNIQUE (path)` | `Path` `gorm:"uniqueIndex"` |
| `idx_sites_managed_by` | `(managed_by)` | `ManagedBy` `gorm:"index"` |

### Relations

| Relation | Columns | Target | Constraint |
| --- | --- | --- | --- |
| Namespace | `namespace_id` | `namespaces.id` | `fk_sites_namespace`, `on_update=NO ACTION`, `on_delete=NO ACTION` |

The unique index on `path` includes soft-deleted rows: a deleted site still
reserves its path. The node shard migration must preserve this behavior or
document a deliberate change.

## `streams`

Owned by `nginx-management-node` after Phase 2; `model.Stream` in
`model/stream.go`.

### Columns

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `path` | `Path` | `string` | `text` | `gorm:"uniqueIndex"` |
| `advanced` | `Advanced` | `bool` | `numeric` | — |
| `namespace_id` | `NamespaceID` | `uint64` | `integer` | `cosy:"batch"`; foreign key to `namespaces.id` |
| — | `Namespace` | `*Namespace` | — | Relation only, not a column |
| `sync_node_ids` | `SyncNodeIDs` | `[]uint64` | `text` | `gorm:"serializer:json"` |
| `remote_enabled` | `RemoteEnabled` | `bool` | `numeric` | — |

### Indexes

| Index | Definition | Source |
| --- | --- | --- |
| `idx_streams_deleted_at` | `(deleted_at)` | `Model.DeletedAt` |
| `idx_streams_path` | `UNIQUE (path)` | `Path` `gorm:"uniqueIndex"` |

### Relations

| Relation | Columns | Target | Constraint |
| --- | --- | --- | --- |
| Namespace | `namespace_id` | `namespaces.id` | `fk_streams_namespace`, `on_update=NO ACTION`, `on_delete=NO ACTION` |

## `access_lists`

Owned by `nginx-management-node` after Phase 2; `model.AccessList` and
`model.AccessRule` in `model/access_list.go`.

### Columns

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `name` | `Name` | `string` | `text` | `gorm:"not null"` |
| `slug` | `Slug` | `string` | `text` | `gorm:"uniqueIndex;not null"`; names the rendered file and is fixed at creation |
| `rules` | `Rules` | `[]AccessRule` | `text` | `gorm:"serializer:json"`; each rule has `type`, `value`, `ref_id`, `note` |
| `fallback` | `Fallback` | `string` | `text` | `gorm:"default:deny"` |

### Indexes

| Index | Definition | Source |
| --- | --- | --- |
| `idx_access_lists_deleted_at` | `(deleted_at)` | `Model.DeletedAt` |
| `idx_access_lists_slug` | `UNIQUE (slug)` | `Slug` `gorm:"uniqueIndex;not null"` |

### Relations

None. `rules[].ref_id` is a logical reference to another access list in the
same database; it is not a SQL foreign key. The import must remap it (see the
ownership rules).

## `upstream_configs`

Owned by `nginx-management-node` after Phase 2; `model.UpstreamConfig` in
`model/upstream_config.go`.

### Columns

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `socket` | `Socket` | `string` | `text` | `gorm:"uniqueIndex"`; `host:port` |
| `enabled` | `Enabled` | `bool` | `numeric` | — |

### Indexes

| Index | Definition | Source |
| --- | --- | --- |
| `idx_upstream_configs_deleted_at` | `(deleted_at)` | `Model.DeletedAt` |
| `idx_upstream_configs_socket` | `UNIQUE (socket)` | `Socket` `gorm:"uniqueIndex"` |

### Relations

None.

## `site_configs`

Owned by `nginx-management-node` after Phase 2; `model.SiteConfig` in
`model/site_config.go`. The two JSON columns are the health-check and alert
configuration structs `HealthCheckConfig` and `SiteHealthAlertConfig`.

### Columns

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `site_key` | `SiteKey` | `string` | `text` | `gorm:"index"`; `cosy:"all:omitempty"` |
| `site_name` | `SiteName` | `string` | `text` | `gorm:"index"` |
| `site_id` | `SiteID` | `uint64` | `integer` | `gorm:"index"`; logical reference to `sites.id` |
| `site_index` | `SiteIndex` | `uint64` | `integer` | `gorm:"index"`; JSON field `index` |
| `host` | `Host` | `string` | `text` | `gorm:"index"`; `host:port` |
| `port` | `Port` | `int` | `integer` | `gorm:"index"` |
| `scheme` | `Scheme` | `string` | `text` | `gorm:"default:'http'"` |
| `display_url` | `DisplayURL` | `string` | `text` | — |
| `custom_order` | `CustomOrder` | `int` | `integer` | `gorm:"default:0"` |
| `health_check_enabled` | `HealthCheckEnabled` | `bool` | `numeric` | — |
| `check_interval` | `CheckInterval` | `int` | `integer` | `gorm:"default:300"`; seconds |
| `timeout` | `Timeout` | `int` | `integer` | `gorm:"default:10"`; seconds |
| `user_agent` | `UserAgent` | `string` | `text` | `gorm:"default:'Nginx-UI Site Checker/1.0'"` |
| `max_redirects` | `MaxRedirects` | `int` | `integer` | `gorm:"default:3"` |
| `follow_redirects` | `FollowRedirects` | `bool` | `numeric` | `gorm:"default:true"` |
| `check_favicon` | `CheckFavicon` | `bool` | `numeric` | `gorm:"default:true"` |
| `health_check_config` | `HealthCheckConfig` | `*HealthCheckConfig` | `text` | `gorm:"serializer:json"` |
| `health_check_alert` | `HealthCheckAlert` | `*SiteHealthAlertConfig` | `text` | `gorm:"serializer:json"` |

### Indexes

| Index | Definition | Source |
| --- | --- | --- |
| `idx_site_configs_deleted_at` | `(deleted_at)` | `Model.DeletedAt` |
| `idx_site_configs_site_key` | `(site_key)` | `SiteKey` `gorm:"index"` |
| `idx_site_configs_site_name` | `(site_name)` | `SiteName` `gorm:"index"` |
| `idx_site_configs_site_id` | `(site_id)` | `SiteID` `gorm:"index"` |
| `idx_site_configs_site_index` | `(site_index)` | `SiteIndex` `gorm:"index"` |
| `idx_site_configs_host` | `(host)` | `Host` `gorm:"index"` |
| `idx_site_configs_port` | `(port)` | `Port` `gorm:"index"` |

### Relations

There is no SQL foreign key on `site_id`. The relation to `sites.id` is
logical and stays logical in the node shard, where both tables live in the same
database.

## `certs`

Owned by `cert-store-node` after Phase 3; `model.Cert` in `model/cert.go`.
`Resource` (type `*CertificateResource`) holds the private key and certificate
material; it is serialized with the encrypted `json[aes]` serializer.

### Columns

| Column | Go field | Go type | SQL type | GORM tag / note |
| --- | --- | --- | --- | --- |
| `name` | `Name` | `string` | `text` | — |
| `domains` | `Domains` | `[]string` | `text` | `gorm:"serializer:json"` |
| `filename` | `Filename` | `string` | `text` | Nginx configuration file name |
| `ssl_certificate_path` | `SSLCertificatePath` | `string` | `text` | — |
| `ssl_certificate_key_path` | `SSLCertificateKeyPath` | `string` | `text` | — |
| `fingerprint` | `Fingerprint` | `string` | `text` | `gorm:"index"` |
| `auto_cert` | `AutoCert` | `int` | `integer` | `AutoCertEnabled`/`Disabled`/`Sync`/`SelfSigned`/`Paused` |
| `challenge_method` | `ChallengeMethod` | `string` | `text` | `http01` or `dns01` |
| `profile` | `Profile` | `string` | `text` | ACME profile |
| `dns_credential_id` | `DnsCredentialID` | `uint64` | `integer` | Foreign key to `dns_credentials.id` |
| — | `DnsCredential` | `*DnsCredential` | — | Relation only, not a column |
| `acme_user_id` | `ACMEUserID` | `uint64` | `integer` | Foreign key to `acme_users.id` |
| — | `ACMEUser` | `*AcmeUser` | — | Relation only, not a column |
| `key_type` | `KeyType` | `certcrypto.KeyType` | `text` | String type from lego |
| `log` | `Log` | `string` | `text` | Issuance log |
| `resource` | `Resource` | `*CertificateResource` | `text` | `gorm:"serializer:json[aes]"`; encrypted private key and certificate material |
| `sync_node_ids` | `SyncNodeIds` | `[]uint64` | `text` | `gorm:"serializer:json"` |
| `issue_node_id` | `IssueNodeID` | `uint64` | `integer` | `gorm:"index"`; zero means the full core issued it |
| `must_staple` | `MustStaple` | `bool` | `numeric` | — |
| `lego_disable_cname_support` | `LegoDisableCNAMESupport` | `bool` | `numeric` | — |
| `disable_authoritative_ns_propagation` | `DisableAuthoritativeNSPropagation` | `bool` | `numeric` | — |
| `enable_common_name` | `EnableCommonName` | `bool` | `numeric` | — |
| `revoke_old` | `RevokeOld` | `bool` | `numeric` | — |
| `self_signed_config` | `SelfSignedConfig` | `*SelfSignedCertConfig` | `text` | `gorm:"serializer:json"` |
| `last_auto_renew_at` | `LastAutoRenewAt` | `*time.Time` | `datetime` | JSON field is `-` |
| `last_auto_renew_error` | `LastAutoRenewError` | `string` | `text` | JSON field is `-` |
| `next_auto_renew_at` | `NextAutoRenewAt` | `*time.Time` | `datetime` | JSON field is `-` |
| `last_renewal_info_check_at` | `LastRenewalInfoCheckAt` | `*time.Time` | `datetime` | JSON field is `-` |
| `auto_renew_schedule_fingerprint` | `AutoRenewScheduleFingerprint` | `string` | `text` | JSON field is `-` |
| `last_expiry_notify_at` | `LastExpiryNotifyAt` | `*time.Time` | `datetime` | JSON field is `-` |
| `last_expiry_notify_not_after` | `LastExpiryNotifyNotAfter` | `*time.Time` | `datetime` | JSON field is `-` |
| `last_expiry_notify_stage` | `LastExpiryNotifyStage` | `string` | `text` | JSON field is `-` |
| `last_deployment_issue_hash` | `LastDeploymentIssueHash` | `string` | `text` | JSON field is `-` |
| `last_deployment_issue_notify_at` | `LastDeploymentIssueNotifyAt` | `*time.Time` | `datetime` | JSON field is `-` |
| `status` | `Status` | `string` | `text` | `pending`/`success`/`failure`/`""` |
| `last_error` | `LastError` | `string` | `text` | — |
| `last_attempt_at` | `LastAttemptAt` | `*time.Time` | `datetime` | — |
| `version` | `Version` | `uint64` | `integer` | `gorm:"not null;default:1"` |

### Indexes

| Index | Definition | Source |
| --- | --- | --- |
| `idx_certs_deleted_at` | `(deleted_at)` | `Model.DeletedAt` |
| `idx_certs_fingerprint` | `(fingerprint)` | `Fingerprint` `gorm:"index"` |
| `idx_certs_issue_node_id` | `(issue_node_id)` | `IssueNodeID` `gorm:"index"` |

### Relations

| Relation | Columns | Target | Constraint |
| --- | --- | --- | --- |
| DNS credential | `dns_credential_id` | `dns_credentials.id` | `fk_certs_dns_credential`, `on_update=NO ACTION`, `on_delete=NO ACTION` |
| ACME account | `acme_user_id` | `acme_users.id` | `fk_certs_acme_user`, `on_update=NO ACTION`, `on_delete=NO ACTION` |

Both targets stay on the controller, so the node shard replaces these
constraints with external `*_uid` keys; see the planned delta below.

## Type mapping

The listing uses SQLite's declared type names. GORM maps the Go types as
follows for these models:

| Go type | Declared SQLite type | Notes |
| --- | --- | --- |
| `uint64`, `int`, `*int` | `integer` | The primary key is `INTEGER PRIMARY KEY AUTOINCREMENT` |
| `string`, `*string`, a string-based type such as `certcrypto.KeyType` | `text` | — |
| `bool` | `numeric` | Stored as `0`/`1`; defaults render as `true`/`false` |
| `time.Time`, `*time.Time`, `*gorm.DeletedAt` | `datetime` | SQLite has no date type; GORM writes a timestamp text value |
| struct or slice with `gorm:"serializer:json"` | `text` | A JSON document |
| struct with `gorm:"serializer:json[aes]"` | `text` | A JSON document encrypted by the core crypto key; only `certs.resource` uses it here |

## Controller tables referenced by the migrated tables

These tables are not frozen by this snapshot. The referenced columns are listed
so a change to them is visible in review.

| Table | Referenced column | Referenced by | Owner |
| --- | --- | --- | --- |
| `namespaces` | `id` | `sites.namespace_id`, `streams.namespace_id` | Controller |
| `dns_credentials` | `id` | `certs.dns_credential_id` | Controller |
| `acme_users` | `id` | `certs.acme_user_id` | Controller |

The legacy import does not add a column to these tables. It derives a
deterministic version 5 `namespace_uid` from the controller namespace id
(`namespace:<id>` under the fixed archive namespace) and keeps the namespace
record on the controller. The certificate references `dns_credential_id` and
`acme_user_id` are not mapped to the node shard yet; see the known gaps.

## Landed node shard schema

This section is **not** part of the frozen block above and does not change its
hash. It records the schema the Phase 2 and Phase 3 migrations created, so a
reviewer can compare the landed shard with the controller schema and see which
controller fields are not carried yet. The shard migrations are registered in
`internal/nodedbshards` and applied by `internal/nodedb.Migrate`; this release
has six of them.

### `nginx-management` (v1-v4)

| Version | Table | Columns | Indexes |
| --- | --- | --- | --- |
| 1 | `sites` | `id`, `uid`, `path`, `namespace_uid`, `advanced`, `remote_enabled`, `managed_by`, `sync_node_ids`, `payload`, `created_at`, `updated_at`, `version` | `uid` unique, `path` unique, `namespace_uid` |
| 2 | `streams` | `id`, `uid`, `path`, `namespace_uid`, `advanced`, `remote_enabled`, `sync_node_ids`, `payload`, `created_at`, `updated_at`, `version` | `uid` unique, `path` unique, `namespace_uid` |
| 3 | `access_lists` | `id`, `uid`, `name`, `slug`, `fallback`, `payload`, `created_at`, `updated_at`, `version` | `uid` unique, `slug` unique, `name` |
| 4 | `upstream_configs` | `id`, `uid`, `socket`, `enabled`, `payload`, `created_at`, `updated_at`, `version` | `uid` unique, `socket` unique, `enabled` |

- `uid` is the external identity and `id` is node-local.
- `namespace_uid` replaces the controller `namespace_id` and its foreign key;
  the namespace itself stays on the controller.
- `sync_node_ids` is retained as a JSON column for import reconciliation; the
  controller remains its authority.
- `payload` holds node-owned fields without a dedicated column (for example a
  site's `description`).
- `site_configs`, the DNS linkage fields and the controller-only certificate
  references are not in this shard yet.

### `cert-store` (v1-v2)

| Version | Table | Columns | Indexes |
| --- | --- | --- | --- |
| 1 | `certificates` | `id`, `uid`, `name`, `filename`, `ssl_certificate_path`, `ssl_certificate_key_path`, `fingerprint`, `domains`, `auto_cert`, `challenge_method`, `profile`, `key_type`, `issue_node_id`, `sync_node_ids`, `status`, `last_error`, `last_attempt_at`, `created_at`, `updated_at`, `version`, `payload`, `sealed_material` | `uid` unique, `(name, uid)`, `status`, `filename`, `issue_node_id`, `fingerprint` |
| 2 | `cert_files` | `cert_uid`, `kind`, `path`, `sha256`, `size`, `updated_at`; primary key `(cert_uid, kind, path)`; `cert_uid` references `certificates(uid)` with `ON DELETE CASCADE` | primary key |

- `sealed_material` holds the AES-256-GCM envelope (`nodedb:v1:`) of the
  certificate resource; it is empty for a metadata-only import or when no sealer
  is configured.
- `cert_files` stores file metadata and fingerprints, not the files.
- `dns_credential_id` and `acme_user_id` are not mapped to the node shard.

### Comparison with the frozen controller schema

| Controller shape | Landed shard |
| --- | --- |
| No `uid` | Every shard table has `uid`; `cert_files` references `certificates.uid` |
| `namespace_id` foreign key | `namespace_uid` external key, no foreign key |
| `sync_node_ids` | Retained as a JSON column |
| `issue_node_id` | Retained in `certificates` |
| Foreign keys to `namespaces`, `dns_credentials`, `acme_users` | Removed; the shards have no controller foreign key |
| Controller DNS fields | Not stored |
| `site_configs` | Not created yet |
| Fields with no dedicated shard column | Stored in the JSON `payload` column |

Update this section whenever a shard migration changes; it does not affect the
frozen hash. Update the frozen block only when the controller models change.

## Drift detection

Any change to the six tables must update this page in the same change:

1. Regenerate the canonical listing with the generator in the appendix.
2. Run the extraction command above and compare the SHA-256.
3. If the listing differs, decide whether the change is additive (a new column
   or index) or a change that affects the node shard migration.
4. Update the listing, the SHA-256 and the [snapshot history](#snapshot-history)
   in the same pull request.
5. If the change is not additive, update
   [Node Database Operations](./node-db-operations.md) and
   [Rollback](./node-db-rollback.md) and plan the node-side migration before
   deploying.

A change to a freeze-relevant tag such as `uniqueIndex`, `index`,
`not null`, `default` or `serializer` is always a snapshot change even if the
Go type did not change.

## Snapshot history

| Date | Commit | SHA-256 | Change |
| --- | --- | --- | --- |
| 2026-11-11 | `f50f7859ed769f5f5660c7b27a29a3051bbf579d` | `e4bd7b607cec36eaf02854c25305fd82855b06fe1d78b482df52645068413f55` | Phase 0 initial freeze of the six migrated tables |

## Appendix: canonical listing generator

This program prints the canonical listing. Put it in a temporary directory
inside the repository so it resolves the module dependencies, then run it from
the repository root with the project toolchain. It creates its database in a
temporary directory, so it never touches a real controller or node database.

```go
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var tables = []string{"access_lists", "certs", "site_configs", "sites", "streams", "upstream_configs"}

func main() {
	dir, err := os.MkdirTemp("", "node-db-schema-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "snapshot.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		panic(err)
	}
	if err := db.AutoMigrate(
		&model.AccessList{}, &model.Cert{}, &model.SiteConfig{},
		&model.Site{}, &model.Stream{}, &model.UpstreamConfig{},
	); err != nil {
		panic(err)
	}
	for _, table := range tables {
		fmt.Printf("table %s\n", table)
		type column struct {
			cid     int
			name    string
			typ     string
			notnull int
			dflt    *string
			pk      int
		}
		var columns []column
		rows, err := db.Raw(fmt.Sprintf("PRAGMA table_info(%q)", table)).Rows()
		if err != nil {
			panic(err)
		}
		for rows.Next() {
			var c column
			if err := rows.Scan(&c.cid, &c.name, &c.typ, &c.notnull, &c.dflt, &c.pk); err != nil {
				panic(err)
			}
			columns = append(columns, c)
		}
		rows.Close()
		sort.Slice(columns, func(i, j int) bool { return columns[i].cid < columns[j].cid })
		for _, c := range columns {
			line := fmt.Sprintf("column %s.%s %s", table, c.name, c.typ)
			if c.notnull == 1 {
				line += " not null"
			}
			if c.dflt != nil {
				line += " default " + *c.dflt
			}
			if c.pk != 0 {
				line += " pk"
			}
			fmt.Println(line)
		}
		type index struct {
			name    string
			unique  int
			origin  string
			partial int
		}
		var indexes []index
		rows, err = db.Raw(fmt.Sprintf("PRAGMA index_list(%q)", table)).Rows()
		if err != nil {
			panic(err)
		}
		for rows.Next() {
			var seq int
			var i index
			if err := rows.Scan(&seq, &i.name, &i.unique, &i.origin, &i.partial); err != nil {
				panic(err)
			}
			indexes = append(indexes, i)
		}
		rows.Close()
		sort.Slice(indexes, func(i, j int) bool { return indexes[i].name < indexes[j].name })
		for _, i := range indexes {
			var columns []string
			info, err := db.Raw(fmt.Sprintf("PRAGMA index_info(%q)", i.name)).Rows()
			if err != nil {
				panic(err)
			}
			for info.Next() {
				var seqno, cid int
				var name string
				if err := info.Scan(&seqno, &cid, &name); err != nil {
					panic(err)
				}
				columns = append(columns, name)
			}
			info.Close()
			line := fmt.Sprintf("index %s.%s (%s)", table, i.name, strings.Join(columns, ", "))
			if i.unique == 1 {
				line += " unique"
			}
			if i.partial == 1 {
				line += " partial"
			}
			fmt.Println(line)
		}
		type foreignKey struct {
			id       int
			seq      int
			ref      string
			from     string
			to       string
			onUpdate string
			onDelete string
			match    string
		}
		var foreignKeys []foreignKey
		rows, err = db.Raw(fmt.Sprintf("PRAGMA foreign_key_list(%q)", table)).Rows()
		if err != nil {
			panic(err)
		}
		for rows.Next() {
			var f foreignKey
			if err := rows.Scan(&f.id, &f.seq, &f.ref, &f.from, &f.to, &f.onUpdate, &f.onDelete, &f.match); err != nil {
				panic(err)
			}
			foreignKeys = append(foreignKeys, f)
		}
		rows.Close()
		sort.Slice(foreignKeys, func(i, j int) bool { return foreignKeys[i].id < foreignKeys[j].id })
		for _, f := range foreignKeys {
			fmt.Printf("foreign_key %s.%s -> %s.%s on_update=%s on_delete=%s\n",
				table, f.from, f.ref, f.to, f.onUpdate, f.onDelete)
		}
	}
}
```

Run it and compare the output with the frozen block:

```bash
GOWORK=off go run ./tmp-node-db-schema-dump.go | sha256sum
```

## References

- [Node Database Ownership Contract](./node-db-ownership.md): who owns the data,
  external IDs and the controller's forbidden operations.
- [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md):
  phases, data migration and test strategy.
- [Node Database Rollback Runbook](./node-db-rollback.md) and
  [Node Database Operations](./node-db-operations.md): the procedures that use
  this schema.
- `model/model.go`, `model/site.go`, `model/stream.go`,
  `model/access_list.go`, `model/upstream_config.go`,
  `model/site_config.go`, `model/cert.go`: the frozen definitions.
- `internal/migrate`: the GORM/gormigrate migrations applied before
  `AutoMigrate`.
