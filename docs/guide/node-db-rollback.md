# Node Database Rollback Runbook

> Status: implemented. The controller ships `nginx-ui node-db` (init, migrate,
> status, backup, restore, verify, export, import, verify-import) and the static
> node module exposes the same lifecycle. The current release creates six shard
> migrations, so a restored database must report `cert-store: 2` and
> `nginx-management: 4`. This page defines the read-only transition, the
> single-writer rule, backup and restore, the artifact and image rollback and
> the drill required by the
> [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md)
> (Phase 5 exit: "rollback to the previous artifacts completes in under 30
> minutes"). Day-two procedures live in
> [Node Database Operations](./node-db-operations.md); the ownership rules are
> in [Node Database Ownership Contract](./node-db-ownership.md).

## What rollback means

Four layers can be rolled back independently. Confusing them is the most common
way to lose data.

| Layer | Rollback action | Data outcome |
| --- | --- | --- |
| Controller image or binary | Deploy the previous image or binary; the controller database is unchanged | No data loss if no schema step ran |
| Node module artifact | Install or roll back the previous module version; the node database is unchanged | Shard migrations are forward-only and additive; an older module that does not know a new column may still run |
| Node database schema and data | `node-db restore` from the backup taken before the change; there is no downgrade migration | Data written after the backup is lost unless it was exported |
| Controller tables | Restore the controller database backup or reverse-export the node records; after Phase 5 the old tables are gone | The largest loss window; keep the read-only tables for one release |

A schema migration is never undone in place. The node-db layer applies ordered,
additive migrations; an older module cannot reverse a column. Rolling back a
schema therefore means restoring a verified backup, not running a "down"
migration. This is deliberate: SQLite cannot make a destructive DDL change safe
without a copy of the data.

Rollback also cannot move data that left the controller. Once the node is the
single writer for a record, only the node (or its backup) has the current
version. The decision table below states the window in which a rollback is
lossless.

The integration baseline is in
[Node DB Integration Baseline](./node-db-integration-baseline.md), including the
observed init/migrate/status/backup/verify/restore runs on the local Docker
controller and the remote node.

## Rollback units and version pinning

| Unit | Pinned by | Rollback mechanism | Evidence to keep |
| --- | --- | --- | --- |
| Controller image or binary | Image tag, release version, `version.json` | Re-deploy the previous tag; keep the previous binary next to the current one | `nginx-ui --version`, image digest |
| Node module artifact | Installed module version, module manifest | `POST /api/modules/<name>/rollback` (the module host retains the previous version) or reinstall the previous artifact | Module version in the registry |
| Node database file | `<dest>.manifest.json` next to each backup | `nginx-ui node-db restore` (or the `db.restore` action) | Manifest `sha256`, `size`, `node_key`, `format_version`, `modules` |
| Node database schema | `nodedb_migrations(module, version, name, checksum, applied_at)` | Restore a backup taken before the migration | `node-db status`: `cert-store: 2`, `nginx-management: 4` for this release, plus the ledger list |
| Controller database | The controller's own backup job | Restore the controller database backup | Controller backup archive |

Pin the controller image and the node module version before every phase. A
rollback that cannot name the exact previous version is not a rollback plan.

## Preconditions

Every phase starts with a backup and a tested restore. The same rule applies to
a rollback drill and to an emergency.

1. **Back up before the change.**
   ```bash
   nginx-ui node-db backup --data-dir <data> --node-key <key> \
     --out <backup-dir>/node.db.$(date -u +%Y%m%dT%H%M%SZ).backup --json
   ```
   The command uses `VACUUM INTO`, refuses an existing destination or manifest
   with `ErrBackupExists`, writes both files `0600` via temp plus rename, and
   writes the sidecar manifest `<out>.manifest.json`. On a live node prefer the
   module action `db.backup` with `params.out`.
2. **Verify the backup.**
   `nginx-ui node-db verify --backup <file> --json`. It checks the manifest, the
   file size, the SHA-256, `PRAGMA integrity_check` and that the snapshot's
   per-module schema versions match the manifest's `modules` map. Add
   `--data-dir <data> --node-key <key>` to also check the live database
   read-only. A tampered or truncated backup fails with `ErrBackupCorrupt`; a
   missing or invalid manifest fails with `ErrBackupManifest`.
3. **Copy it off the node.** A backup next to the database is not a backup when
   the disk or the directory is the failure. Copy the pair (file plus
   `.manifest.json`) to a different host or storage.
4. **Record the versions.** Controller image digest, module versions,
   `node-db status` for every node (path, node key, modules, ledger) and the
   node key.
5. **Keep the last good backup and one older backup.** Do not rotate away the
   only pre-change copy.

### Manifest fields

```json
{
  "format_version": "nodedb.v1",
  "node_key": "<node-key>",
  "created_at": "2026-11-10T18:59:09Z",
  "size": 135168,
  "sha256": "<lowercase hex>",
  "modules": { "cert-store": 2, "nginx-management": 4 }
}
```

`size` is the byte size of the backup file, `sha256` covers the whole backup
file, and `modules` maps each module name to its highest applied schema
version at backup time.

## Read-only transition and the single writer

The plan requires read-only, then a single writer, then cleanup. No record is
ever written by two processes.

### Read-only transition

1. Announce the window and freeze UI writes for the affected feature.
2. Wait for in-flight requests to finish; do not start a migration while a
   write is open.
3. Put the controller table path into read-only mode. This is enforced by the
   controller code (the write handlers return a conflict or the feature flag is
   off), not by SQLite: the controller shares one database, so a global
   `PRAGMA query_only` would break every other feature. The enforcement point
   must be a single guard that every migrated write path calls.
4. Confirm that no code path still writes: run the read-only test suite, grep the
   migrated handlers for write calls, and watch the controller log for write
   attempts during a smoke test.
5. Only then enable node writes; the node becomes the single writer for those
   records.

Rolling the transition itself back is procedure B below: flip the read path to
the controller tables and redeploy the previous artifact. It is lossless only
while the controller tables are still complete and no node write has landed.

**Current state:** the controller adapters still route to the controller tables
(Phase 2 is partial). The node shards, store, provider and import/verify tooling
are landed, but the read-only transition has not started, so today a Phase 2
artifact rollback is data-neutral. The transition gates below apply when the
adapter switch lands.

### Single-writer rules

| Rule | Mechanism |
| --- | --- |
| One writing process per node database | The node process owns the file; the controller never opens it; no shared filesystem between nodes |
| A maintenance CLI does not race the owner | `node-db init/migrate/backup/restore/import` open read-write; run them with the owning node process stopped, or use the module actions that run inside it |
| Writers serialize | The node-db writer transaction uses `BEGIN IMMEDIATE`; `ReadTx` serves readers |
| A busy database waits instead of failing | `busy_timeout` is set on open (`DefaultBusyTimeout`); a timeout is retried, not bypassed |
| Inspection never writes | `node-db status` and `verify` open read-only (`Config{ReadOnly: true}`); a write attempt returns `ErrReadOnly` |
| No second copy is promoted | A restored database keeps its node key; a mismatched key returns `ErrNodeKeyMismatch`, and restore checks the manifest node key before replacing anything |

The switch must also stop every other writer: a leftover cron job, an old
container that still mounts the data directory, or a second full core pointed at
the same node. Check the process list and the mounted paths before declaring the
single writer.

## Rollback decision matrix

| Symptom | Roll back | Procedure | Data risk |
| --- | --- | --- | --- |
| The new controller image fails before any node read or write switched | Controller image | A | None |
| The new node module cannot start or its migration fails | Node module artifact; a failed migration rolls back inside its transaction | A | None if the migration rolled back; verify with `node-db status` |
| The node module is older than the node schema and rejects a new column | Node database to the pre-upgrade backup | C | Writes after the backup are lost |
| Row counts or hashes show a write reached the wrong side | Read path back to the controller tables, node DB kept for inspection | B, then C | Node-side writes after the switch are not in the controller |
| Certificate material fails to decrypt (`ErrDecrypt`) | Node database backup plus the matching sealer key | C | Writes after the backup are lost; a lost sealer key is unrecoverable |
| `status` reports integrity other than `ok` | Last verified backup | C | Writes after the backup are lost |
| The controller tables are read-only and exports are still available | Controller image plus export/import | A then D | None while the controller still has the records |
| The controller tables were dropped (Phase 5) | Controller database backup plus the previous image | A plus the controller restore | All controller-side writes after the backup are lost |
| A backup is reported missing, tampered or from another node | Do not restore it; use the next verified backup | C | Depends on the backup age |

## Procedure A: roll back the artifact (no data change)

1. Stop the feature writes: disable the affected module or set the feature flag
   off. Do not uninstall it; uninstall removes the module data directory.
2. Deploy the previous controller image or binary.
3. Roll the node module back with the module host rollback (the retained
   previous version) or reinstall the pinned artifact.
4. Start the service and confirm the versions: `nginx-ui --version`, the module
   registry version, and `nginx-ui node-db status --data-dir <data> --node-key <key>`
   with `cert-store: 2` and `nginx-management: 4` (or the versions the older
   artifact expects).
5. Run the smoke checks in [Verification](#verification).
6. Re-enable writes only after every check passes.

No node DB file is touched. If the older module refuses the newer schema, stop
and use procedure C.

## Procedure B: switch reads back to the controller tables

Only valid inside the transition window, while the controller tables are
complete and before the records became node-authoritative. Today the adapters
still read the controller tables, so this is the default state.

1. Stop node writes (disable the module).
2. Flip the read path: set the capability/feature flag back to the controller
   provider, or redeploy the previous controller artifact.
3. Verify parity: compare list endpoints, row counts and the latest
   `updated_at` per table between the controller and the node snapshot.
4. If the node accepted writes after the switch, treat those records as
   divergent. Either reconcile them forward (`node-db export` then
   `node-db import`) or roll back further with procedure C and accept the loss
   window; never let both sides keep writing.
5. Keep the node database on disk until the incident review. It is evidence.

## Procedure C: restore the node database from a backup

1. Stop the node process (or the module) so no writer holds the file.
2. Confirm the destination has no live `-wal` or `-journal` file. The restore
   refuses a non-empty sidecar with `ErrBackupLiveJournal`; the guard cannot
   see a missing or zero-length file, so also verify that no node process or
   cron writer is running.
3. Verify the backup and the node key:
   ```bash
   nginx-ui node-db verify --backup <file> --json
   nginx-ui node-db restore --data-dir <data> --node-key <key> --backup <file> --json
   ```
   `restore` validates the manifest, size, SHA-256, integrity and module
   versions, refuses a manifest node key that differs from `--node-key`, then
   replaces the destination atomically (temp file, `fsync`, rename, `0600`).
   Only after the writers are confirmed stopped may `--allow-live-journal` be
   used; it removes stale sidecars before restoring.
4. The command reopens the restored database read-only and checks integrity;
   confirm `cert-store: 2` and `nginx-management: 4` for this release.
5. Fix permissions if the file was copied by hand: directory `0700`, database
   `0600`, owned by the node user.
6. Run the [Verification](#verification) checks.

The node module equivalent is the `db.restore` action with `params.backup` and
optional `params.allow_live_journal`.

Emergency fallback when no CLI or module binary is available (accepts no
cryptographic verification, so only after checking the manifest by hand):

```bash
# On the node, with the node process stopped.
cat node.db.backup.manifest.json   # read sha256, size and node_key
sha256sum node.db.backup           # must equal the manifest "sha256"
stat -c '%s' node.db.backup        # must equal the manifest "size"
ls node.db-wal node.db-journal     # must not exist; restore only when absent
mv node.db node.db.failed
cp node.db.backup node.db
chmod 600 node.db
# Keep node.db.failed until the incident is closed.
```

## Procedure D: discard the node database and re-import

Use it before the node is authoritative, when the controller still has the
records.

1. Stop the node module. Do not uninstall it; uninstall removes the module data
   directory.
2. Move `<node-db-dir>` aside (never delete it during an incident).
3. Export from the controller and import into a fresh node database:
   ```bash
   nginx-ui node-db export --config <app.ini> --node-key <key> [--include-local] --out <archive>.json --json
   nginx-ui node-db import --in <archive>.json --data-dir <data> --node-key <key> --json
   nginx-ui node-db verify-import --in <archive>.json --data-dir <data> --node-key <key> --json
   ```
   The import is idempotent by deterministic `uid`; a fresh database gets new
   node-local integers but the same `uid` values when the export is the same.
4. Verify row counts, `uid` sets and certificate file fingerprints; keep the
   moved directory until the incident review.

## Irreversible changes

| Change | Why irreversible | Guard |
| --- | --- | --- |
| Dropping or renaming a shard column | An older artifact cannot read the new shape | Additive migrations only; no drop or rename in the same release |
| Dropping the controller tables | Every controller-side copy is gone | Keep them read-only for one full release; drop only after a successful drill |
| Rotating the node sealer without re-sealing | Old values fail with `ErrDecrypt` | Back up before rotation and re-seal in one controlled step; no rotation command exists yet |
| Changing `archive.UIDNamespace` or the `node-db-export/v1` format | Every derived `uid` changes and import stops being idempotent | Treat the namespace and the format id as a compatibility contract |
| Reusing a node key for a different node | The key is the identity in `nodedb_meta` | Keep the controller node record; a new key means a new empty database |
| Promoting a backup with a different key | `ErrNodeKeyMismatch` blocks it; restore also checks the manifest key | Restore only to the node with the recorded key |

## The 30-minute rollback drill

Goal: from a failed Phase 2 or Phase 3 upgrade on the integration node
(`192.168.2.30`, plan section 7), return to the previous controller image and
node module with verified data in under 30 minutes.

Prepare: the previous image tag and module artifact, the pre-upgrade backup pair
(database plus manifest), a copy of the backup off the node, a terminal on the
node and a stopwatch. Announce the drill; no other work runs on the node.

| Minute | Step | Action | Expected evidence |
| --- | --- | --- | --- |
| 0-2 | Freeze and record | Disable the affected module or flag; record the image digest, module version, node key and `node-db status` | Version notes in the incident log |
| 2-5 | Back up | `node-db backup --data-dir ... --node-key ... --out ...`, then `node-db verify --backup ...`; copy the pair off the node | Manifest with `sha256`, `size`, `node_key`, `modules` |
| 5-8 | Stop writers | Stop the node process; confirm no `-wal`/`-journal` and no second writer process | `ps` output and directory listing |
| 8-12 | Roll back the artifacts | Deploy the previous image and module; do not uninstall (uninstall removes data) | Version command output |
| 12-16 | Restore only if needed | `node-db restore --data-dir ... --node-key ... --backup ...` from the pre-upgrade backup | Exit 0; restored `cert-store: 2`, `nginx-management: 4`, integrity ok |
| 16-20 | Start and check | Start the service; check the log for `ErrNodeKeyMismatch`, `ErrBackupCorrupt`, `ErrChecksumMismatch` and migration failures | Clean log excerpt |
| 20-25 | Verify data | Run the [Verification](#verification) table: status integrity, versions, row counts, `uid` sets, certificate decrypt, nginx test | Command output and API responses |
| 25-28 | Smoke test | Load the affected pages and API endpoints; confirm the module absence shows the disabled state, not stale controller data | Screenshot or HTTP response |
| 28-30 | Close or escalate | Record the elapsed time and every deviation; re-enable writes only after the checks pass | Drill report with timings |

Abort the drill and escalate if a restore cannot be verified, if a key mismatch
appears, or if the elapsed time passes 25 minutes before the smoke test. A drill
that fails its budget is a finding; do not retry it silently.

## Verification

| Check | How | Expected |
| --- | --- | --- |
| Database integrity | `node-db status --json` (or `verify --data-dir ... --node-key ...`) | `integrity: "ok"` |
| Schema versions | `node-db status --json` and `verify` | `cert-store: 2`, `nginx-management: 4` for this release; the manifest `modules` map matches on restore |
| Migration drift | Open the database; a changed migration checksum returns `ErrChecksumMismatch` | No drift |
| Row counts | Compare per-table counts with the pre-change record | Equal, or explained by the documented loss window |
| External identity | Compare the `uid` set per table with the export (only applies to imported records) | No missing or reused `uid` |
| Import parity | `node-db verify-import --in <archive> --data-dir ... --node-key ...` | Exit 0; no expected/actual diff |
| Certificate material | Read one certificate with the secrets grant; a failure is `ErrDecrypt` | Material decrypts; no plaintext key in logs |
| Private-key scope | Confirm no key file left the node | No key material on the controller |
| nginx | `nginx -t` then reload through the node module | Test passes; reload succeeds |
| Capability state | Request the affected API with the module disabled | Disabled or 404; never stale controller rows |
| Backups | Manifest present; `sha256` matches; off-node copy exists | True |

## Phase rollback matrix

| Phase | Change landed | Rollback action | Data at risk |
| --- | --- | --- | --- |
| 0 | Documentation only | Revert the documentation | None |
| 1 | `internal/nodedb` foundation | Remove the package; no data was moved | None |
| 2 | `nginx-management` shard tables/store/provider/import/verify (partial: adapters still route to the controller tables) | Disable the module and keep the controller read path; restore the previous image; the node shard is not authoritative yet | None today; node writes once the adapter switch lands |
| 3 | `cert-store` shard records/files/encryption/import (partial: ACME issuance and artifact switch pending) | Restore the previous image and module; the controller certificate store remains authoritative for now | Certificates imported only on the node; a lost sealer key is unrecoverable |
| 4 | Idempotent archive import/verify tooling (partial: controller task dispatch, retry and offline handling pending) | Stop the task scheduler; keep idempotency keys; re-run after the rollback | Duplicate tasks if idempotency keys are cleared |
| 5 | Cutover and controller table removal (pending) | Restore the controller database backup and the previous image; the node databases stay authoritative for node records | Controller writes after the backup; this is why old tables stay read-only for one release |

## Known gaps

The plan's [known gaps](./node-db-migration-plan.md#known-gaps) list the open
integration items. The ones that change a rollback decision are:

- the module host does not export `NGINX_UI_NODE_DB_ROOT`,
  `NGINX_UI_NODE_KEY` and `NGINX_UI_NODE_DB_KEY` yet, so a node needs a manual
  wrapper until pairing supplies the node key;
- there is no static node-side CLI; the controller CLI is CGO/glibc and does not
  run on an Alpine/musl node, so use the static module there;
- certificate controller timestamps are not preserved in the cert shard;
- local-only access lists and upstreams are not transitively included for a
  remote node export (`--include-local` is the escape hatch);
- controller-only certificate references (`dns_credential_id`,
  `acme_user_id`) are not mapped to the node shard;
- `--with-secrets` archives are plaintext key material in a `0600` file.

## References

- [Node Database Ownership Contract](./node-db-ownership.md): invariants,
  ownership and forbidden controller operations.
- [Node Database Operations](./node-db-operations.md): CLI reference, node
  action protocol, backup, restore, node replacement, permissions and keys.
- [Node Database Schema Snapshot (Phase 0)](./node-db-schema-snapshot.md): the
  frozen schema, its hash and the landed shard tables.
- [Node DB Integration Baseline](./node-db-integration-baseline.md): the
  observed local and remote evidence.
- [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md):
  phases, status and known gaps.
- `internal/cmd/nodedb.go`, `internal/cmd/nodedb_legacy.go`,
  `cmd/nginx-nodedb-module`: the CLI and the node action implementation.
- `internal/nodedb`: `Config`, `Open`, `Backup`, `VerifyBackup`, `Restore`,
  `RestoreWithOptions`, `IntegrityCheck`, `Version`, `AppliedMigrations` and
  the error sentinels quoted above.
