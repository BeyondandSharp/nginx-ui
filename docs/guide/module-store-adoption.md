# Moving a Store Behind the Storage Contract

This page is the practical checklist for moving a core-owned record store to a
per-module storage provider. It captures the pattern proven by the notify,
backup, license, certificate, ACME, DNS and users-base pilots. The normative
contract and status table live in
[Module Storage Contract](./module-storage-contract.md).

## Decide first

Two questions decide whether the contract applies:

1. **Is the source of truth a record store?** A table with rows that a module
   owns qualifies. A file tree that a parser interprets (NGINX sites, streams,
   upstreams, snippets, templates) does not: keep the parser and treat the
   module as adapter-only.
2. **Who writes?** Start with a read-only provider (`get`/`list`/`count`) if the
   write path carries domain invariants (issuance, cron scheduling, password
   hashing). Add `put`/`delete` once the module can enforce its rules through
   the contract.

A pilot may be partial. Record the read/write split in the status table rather
than pretending the store is fully moved.

## Checklist

### 1. Name the collection

`<module-owner>/<store-name>`, for example `notify/notifications`,
`backup/auto_backup`, `cert-store/certificates`. Collection names are API: a
rename breaks grants, audit entries and event types.

### 2. Split data from secrets

- `Data` holds the non-sensitive fields the API and consumers need.
- `Secrets` holds passwords, private keys, tokens, S3 credentials and provider
  configuration. It is returned only to a caller with the secrets grant.
- If the table already uses the `json[aes]` serializer, the provider still
  re-encodes the field into `Secrets`; callers without the grant receive nil.
- Never expose credential material in `Data`, not even hashed passwords when
  the management API does not need them (see `users-base/users`).

### 3. Implement the provider

Start with the read operations and add writes only when the module can enforce
its own rules:

```go
func (p *Provider) Collections() []storageapi.Collection { ... }
func (p *Provider) Operations() []string {
    return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
}
func (p *Provider) Serve(ctx context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error)
```

Keep provider-side filters small and explicit (`name_like`, `ids`,
`description_like`, ...). The API keeps its page-number response by combining
`Count` with cursor pages, as the notify and backup pilots do.

For writes:

- create when `Record.ID == ""`, `version=1`;
- update only with `IfVersion`, then `version+1`, `conflict` on stale;
- delete accepts the same guard;
- reject secret writes from a caller without the secrets grant;
- keep credentials when an update omits `Secrets`.

### 4. Own the module state

The proven shape is a package singleton with `Initialize(db, broker)` and
`Disable()` plus one read client and grants:

```go
target.Register(instance)
target.Grant(consumerName, Collection)
target.GrantSecrets(consumerName) // only when secrets are returned
client, _ := target.Client(consumerName, nil)
```

Tests must create a fresh broker and inject it, so package state does not leak
between tests. `Initialize` is idempotent for the same broker.

### 5. Hook the module lifecycle

`Start` registers the provider, `Stop` unregisters it. A module that is
disabled must not serve data: helpers return `ErrDisabled` and callers do not
fall back. Fallback to GORM is only for the window before the host
bootstrapped storage.

The notify pilot also registers from the kernel bootstrap because notification
writes happen before module start; document any similar early consumer.

### 6. Move the API without changing the contract

Keep the existing response shape while replacing the read:

- page-number APIs keep `{data, pagination}` (`total`, `per_page`,
  `current_page`, `total_pages`, snake_case);
- service-token redaction stays in the API layer even when the provider returns
  secrets;
- preserve ordering that clients or tests rely on (an index cursor keeps the
  embedded license order; certificate and domain lists stay ID-ascending);
- fall back only on `ErrUnavailable`/`ErrDisabled`.

### 7. Test the edges

At minimum:

- filters, cursor pages and `Count`;
- secret returned with the grant and nil without it;
- disabled module returns `ErrDisabled`;
- version conflict and delete guard for writes;
- response no longer contains credentials in `Data`;
- CI command: `GOWORK=off go test -tags=unembed -race -cover -count=1 ./...`.

## Pitfalls seen in the pilots

- **GORM defaults**: `gorm:"default:1"` turns a zero `Enabled` into true on
  create; a test that wants a disabled row must update it after create.
- **After-find hooks**: computed fields such as the user MFA view must travel in
  `Data`, otherwise the provider response differs from the GORM response.
- **Cursor order**: switching between ID order and index order changes list
  output; pick the order the API already had.
- **Page-number compatibility**: use `Count` plus cursor walks instead of
  inventing a new pagination contract.
- **Secrets in responses**: provider `Secrets` are decrypted material; redact
  them in the API for read-only service tokens.
- **Global brokers**: never reuse a package-level broker across tests; grant and
  registration collisions surface as flaky failures.

## Status

| Store | Collection | Reads | Writes | Notes |
| --- | --- | --- | --- | --- |
| Notifications | `notify/notifications` | Done | Done (put/delete) | Kernel bootstrap; disabled module refuses writes |
| Notification channels | `notify/channels` | Done | Done (create/modify/delete API) | Config in Secrets; API validation in the handler |
| Auto backup | `backup/auto_backup` | Done | Done (create/modify/delete API) | S3 keys in Secrets; validation before write, cron reconciled after |
| License | `license/components` | Done | Unsupported | Embedded inventory, no database |
| Certificates | `cert-store/certificates` | Done | Partial (status, schedule, expiry, log, draft find/create/refresh, deployment state) | Material in Secrets |
| ACME accounts | `acme/accounts` | Done | Not yet | Key and EAB HMAC in Secrets |
| DNS credentials | `acme/dns_credentials` | Done | Not yet | Provider config in Secrets |
| DNS domains | `dns/domains` | Done | Done (domain CRUD + DDNS config) | Joined credential config in Secrets; provider API record operations stay in the module |
| Users | `users-base/users` | Done | Partial (profile fields) | Credential material never exposed; creation and passwords stay in the service |
| NGINX management | — | — | — | Adapter-only; file-tree source of truth |

## Remaining candidates

1. `users-base` credential/session writes (authentication-critical; only profile fields are writable).
2. DNS record operations stay remote provider API calls, not storage writes.
3. Certificates keep a few compatibility fallbacks; the remaining record writes
   are provider-first.
4. Event consumers beyond the WebSocket broadcast.
