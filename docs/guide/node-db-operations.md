# Node Database Operations

> Status: implemented. The controller binary ships the `nginx-ui node-db`
> command group (init, migrate, status, backup, restore, verify, export, import,
> verify-import) and the static `nginx-nodedb-module` artifact exposes the same
> lifecycle over the node module protocol. The current release creates six
> shard migrations: `nginx-management` versions 1-4 (sites, streams,
> access lists, upstream configs) and `cert-store` versions 1-2 (certificate
> records and certificate file metadata). This page is the operator reference:
> CLI flags and examples, the node action protocol and environment, backup and
> restore, node replacement, permissions, key handling and offline nodes. The
> rollback window and drill live in
> [Node Database Rollback Runbook](./node-db-rollback.md); the ownership rules
> are in [Node Database Ownership Contract](./node-db-ownership.md).

## Roles

| Role | Runs on | May | Must not |
| --- | --- | --- | --- |
| Controller operator | The controller host | Run `nginx-ui node-db` as a maintenance tool against a quiescent node database; read node records through the module API | Run a lifecycle command concurrently with a process that writes the same node database |
| Node operator | The node | Run the static `nginx-nodedb-module` actions (init, migrate, status, backup, verify, restore, import) and inspect a copy | Copy the file to another node and open it there |
| Module | The node | Read and write its own tables through `internal/nodedb`; run its migrations | Open another module's tables or the controller database |

## Data directory and permissions

### Layout

| Item | Path | Mode |
| --- | --- | --- |
| Node database directory (local full core) | `<data>/node-db/<node-key>/` | `0700` |
| Node database (local full core) | `<data>/node-db/<node-key>/node.db` | `0600` |
| Node database (node module) | `<NGINX_UI_NODE_DB_ROOT>/<node-key>/node.db` | `0600` |
| Backup file | Operator-chosen; the integration convention is `<data>/node-db-backups/node.db.<utc>.backup` | `0600` |
| Backup manifest | The backup file plus `.manifest.json` | `0600` |
| Export archive | `--out` path; the integration convention is `<data>/node-db-exports/node-db-export.<utc>.json` | `0600` |
| Key file | Operator-chosen; for example `<data>/node-db/node-db.key` | `0600`, raw 32 bytes or base64 |

`<data>` is the core data directory that holds `app.ini` and the controller
database (default `/etc/nginx-ui`); the CLI takes it as `--data-dir`. On a node
the module reads `NGINX_UI_NODE_DB_ROOT` and builds
`<root>/<node-key>/node.db`; set the root to the module data root
(`NGINX_UI_MODULE_DATA_ROOT`, default `/etc/nginx-ui/module-data`) or to a
dedicated node-db directory.

The node key is an opaque, non-empty, safe path element: use the decimal
controller node id for a managed node and `0` for the local full core.
`internal/nodedb` rejects `.`, `..`, path separators and NUL in the key. The
directory is created `0700` and every database file `0600`.

The node database is **not** inside a module data directory, so uninstalling a
module does not delete it. That is deliberate: the records outlive an artifact
rollback.

### Permissions

1. Run the node process as a dedicated user (or as root when nginx requires it)
   and own the database directory recursively:
   `chown -R <user>:<group> <node-db-dir>`.
2. Keep the directory `0700` and every file `0600`; the library enforces this
   on create but not after a manual copy. Fix it with
   `chmod 700 <node-db-dir> && chmod 600 <node-db-dir>/node.db*`.
3. Do not share the directory over NFS, SMB or a container bind mount that two
   processes can write. SQLite locking over a network filesystem is unreliable
   and breaks the single-writer rule.
4. A container must mount the data directory as a local volume, not as an
   overlay path that is recreated on every run. The same volume must survive a
   container replacement, or the node loses its records.
5. Set `umask 077` for the service if the process creates files outside the
   library, so a copied backup cannot inherit a group-readable mode.
6. On an SELinux host, give the service context access to the directory (for
   example `semanage fcontext -a -t <service>_var_lib_t '<node-db-dir>(/.*)?'`
   followed by `restorecon -R`), then verify with `ls -Z`.
7. Keep at least 2x the database size free on the disk; `VACUUM INTO` writes a
   full second copy and SQLite needs room for the WAL.

### Permission checklist

| Check | Command | Expected |
| --- | --- | --- |
| Directory mode | `stat -c '%a %U:%G' <node-db-dir>` | `700` and the node user |
| Database mode | `stat -c '%a %U:%G' <node-db-dir>/node.db` | `600` and the node user |
| Key file mode | `stat -c '%a' <key-file>` | `600`; group/other bits are rejected |
| No stray WAL | `ls <node-db-dir>/node.db-wal` | Only while the node runs; gone after a clean stop |
| No second mount | `findmnt -T <node-db-dir>` | A local filesystem, not NFS/SMB |
| Free space | `df -h <node-db-dir>` | At least 2x the database size |

## CLI reference

The CLI is linked into the controller binary. It opens one node database and
never starts the server, so it is the preferred maintenance tool for the local
full core and for operations over `ssh` or `docker exec`. On a node that
cannot run the controller binary (for example Alpine/musl), use the static
`nginx-nodedb-module` instead; see
[Node action protocol](#node-action-protocol).

```bash
nginx-ui node-db --help
```

Common flags:

| Flag | Meaning |
| --- | --- |
| `--data-dir PATH` | Data directory; the database is `<data-dir>/node-db/<node-key>/node.db`. Required for init, migrate, status, backup, restore, import and verify-import |
| `--node-key KEY` | Node key; `--node` is an accepted alias. Required for the same commands; optional for verify |
| `--key-file FILE` | Optional sealer key file; 32 raw bytes or base64, mode `0600` |
| `--json` | Print the successful result as indented JSON |

### init

Creates the database and applies every registered shard migration. It fails when
the database file already exists, so it never adopts or overwrites an existing
file.

```bash
nginx-ui node-db init --data-dir /var/lib/nginx-ui --node-key 0 --json
```

### migrate

Creates the database when it is absent and applies every pending migration;
re-running it is idempotent.

```bash
nginx-ui node-db migrate --data-dir /var/lib/nginx-ui --node-key 0 --json
```

### status

Opens the database **read-only** and reports the path, node key, format version,
size, integrity, per-module schema versions and the applied migration ledger.

```bash
nginx-ui node-db status --data-dir /var/lib/nginx-ui --node-key 0 --json
```

The current expected versions are `cert-store: 2` and
`nginx-management: 4` (six migrations). A restored database that reports lower
versions came from an older release; a higher version came from a newer one.

### backup

Writes a consistent snapshot with `VACUUM INTO` and a manifest next to it. It
refuses an existing destination or manifest, so use a fresh UTC-timestamped
name.

```bash
nginx-ui node-db backup --data-dir /var/lib/nginx-ui --node-key 0 \
  --out /var/lib/nginx-ui/node-db-backups/node.db.$(date -u +%Y%m%dT%H%M%SZ).backup --json
```

The output names the backup and `<out>.manifest.json`; both files are `0600`.

### restore

Verifies the backup (manifest, size, SHA-256, integrity and module versions),
checks that the manifest node key matches `--node-key`, atomically replaces the
destination (temp file, `fsync`, rename, `0600`), then reopens it read-only and
runs an integrity check.

```bash
# Stop every writer first.
nginx-ui node-db restore --data-dir /var/lib/nginx-ui --node-key 0 \
  --backup /var/lib/nginx-ui/node-db-backups/node.db.20261110T185909Z.backup --json
```

A destination with a non-empty `-wal` or `-journal` sidecar is refused with
`ErrBackupLiveJournal`. The guard cannot see a missing or zero-length sidecar,
so stopping and verifying the writers is mandatory. Only then may
`--allow-live-journal` be used; it removes stale sidecars before restoring.

### verify

Verifies a backup's manifest, size, SHA-256, integrity and module versions.
When `--data-dir` and `--node-key` are given together, it also opens the live
database read-only and runs a full integrity check.

```bash
nginx-ui node-db verify --backup /var/lib/nginx-ui/node-db-backups/node.db.20261110T185909Z.backup --json
nginx-ui node-db verify --backup <backup> --data-dir /var/lib/nginx-ui --node-key 0 --json
```

The live check also requires the manifest node key to match `--node-key`.

### export

Exports legacy controller rows into a `node-db-export/v1` archive. The default
is metadata-only. Provide exactly one of `--config` (controller `app.ini`) or
`--database` (controller SQLite file). `--with-secrets` requires
`--config` and includes certificate material, so the resulting archive is a
plaintext secret in a `0600` file.

```bash
# Metadata-only export of the local full core (node key 0).
nginx-ui node-db export --config /etc/nginx-ui/app.ini \
  --out /var/lib/nginx-ui/node-db-exports/node-db-export.$(date -u +%Y%m%dT%H%M%SZ).json --json

# Filtered export for node 7, including local-only access lists and upstreams.
nginx-ui node-db export --database /etc/nginx-ui/database.db --node-key 7 --include-local \
  --out /tmp/node-7-export.json --json

# Export with certificate material (plaintext archive, mode 0600).
nginx-ui node-db export --config /etc/nginx-ui/app.ini --with-secrets \
  --out /tmp/node-0-export-with-secrets.json --json
```

Export refuses to overwrite an existing archive. The JSON result carries the
format, source (app version, database, node key), options, table counts,
manifest (per-table count and aggregate hash), size and SHA-256.

### import

Imports a `node-db-export/v1` archive into one node database. The import is
idempotent by deterministic `uid`, so re-running it against the same archive
does not duplicate records.

```bash
nginx-ui node-db import --in /tmp/node-0-export.json \
  --data-dir /var/lib/nginx-ui --node-key 0 --json
```

The report lists records per table and, per shard, `created`, `updated`,
`skipped` and `errors`. Certificate material is imported only when a sealer key
is available (`--key-file` here, `NGINX_UI_NODE_DB_KEY` for the module);
otherwise the metadata is imported and the material is reported as skipped.

### verify-import

Verifies an imported archive against a node database and exits non-zero on any
difference. The report shows per-table expected and actual counts, the expected
and actual aggregate hashes, missing/extra/mismatched `uid` values, and the
certificate file fingerprint checks.

```bash
nginx-ui node-db verify-import --in /tmp/node-0-export.json \
  --data-dir /var/lib/nginx-ui --node-key 0 --json
```

### Migration tool caveats

1. **`export --node-key` is a numeric controller id.** The exporter filters on
   the controller's numeric `SyncNodeIDs` and requires a non-negative decimal
   controller node id. Import, verify-import and the module actions treat the
   node key as an opaque, safe path element; the same numeric string is normally
   used on both sides.
2. **Absent certificate files do not fail verification.** verify-import and the
   module verify actions report a recorded certificate file as `absent` when the
   path no longer exists on the node (there is no fingerprint to compare).
   `files_failed` counts only mismatched or unreadable files that exist, so a
   green verify means the metadata, the per-table hashes and the existing file
   fingerprints match.
3. **A repeated export is stable inside, not byte-identical.** Re-exporting the
   same controller rows keeps the same deterministic `uid` values and the same
   manifest hashes, but the archive file's own SHA-256 changes because
   `metadata.created_at` records the export time. A different archive hash is
   not corruption; compare the manifest and the `uid` values.
4. **`--with-secrets` sets the secret policy even without material.**
   `--with-secrets` records `secret_policy: "material-included"` whenever the
   flag is set. A certificate whose controller record has no material
   (`resource` NULL) imports with `included: true`, `imported: 0`,
   `skipped: 0`, which is not an error.

### Exit codes and JSON

- A successful command exits `0`. With `--json`, its payload is printed as
  indented JSON.
- A failure is reported by the CLI as an error on stderr with exit status `1`;
  `--json` formats successful output only and does not turn an error into a
  JSON envelope. Automation must check the exit status.
- `verify` can print its JSON payload and still exit non-zero when the optional
  live integrity check fails; read `live_integrity` as well as the exit code.
- `verify-import` prints the diff report (JSON or text) and then exits non-zero
  on any difference.

### Key file rules

`--key-file` accepts a file holding **32 raw bytes or a base64-encoded
32-byte key** (standard, raw, URL-safe and raw URL-safe encodings). The file must
be mode `0600`: any group or other permission bit is rejected with a message
asking for `chmod 600`. The same key format applies to
`NGINX_UI_NODE_DB_KEY` for the module. The key never goes into the database,
the manifest or a log.

```bash
head -c 32 /dev/urandom > /var/lib/nginx-ui/node-db/node-db.key
chmod 600 /var/lib/nginx-ui/node-db/node-db.key
```

## Node action protocol

The node-side interface is `cmd/nginx-nodedb-module`, built as a CGO-free static
artifact (about 7.6 MB on linux/amd64). It follows the node module protocol:
JSON lines on stdin and JSON lines on stdout. It serves **one request and exits**
unless `NGINX_UI_MODULE_WORKER=1`, in which case it keeps serving until stdin
closes. It opens no listener. Every failure is returned as
`{"ok":false,"error":"..."}` and the process exits `0`; automation must inspect
the JSON body.

```text
{"action":"db.status"}
{"ok":true,"path":"...","node_key":"7","format_version":"nodedb.v1","size":135168,"integrity":"ok","modules":{"cert-store":2,"nginx-management":4},"migrations":[...]}
```

Environment:

| Variable | Meaning |
| --- | --- |
| `NGINX_UI_NODE_DB_ROOT` | Parent of `<node-key>/node.db`; required |
| `NGINX_UI_NODE_KEY` | Node key; required |
| `NGINX_UI_NODE_DB_KEY` | Optional sealer key, 32 raw bytes or base64 |
| `NGINX_UI_MODULE_WORKER` | `1` keeps the process serving after the first request |

Actions:

| Action | Parameters | Effect |
| --- | --- | --- |
| `db.init` | — | Create the database and apply all shard migrations; fails if it exists |
| `db.migrate` | — | Create when absent and apply pending migrations |
| `db.status` | — | Read-only status: path, node key, format, size, integrity, modules, ledger |
| `db.backup` | `out` | Write a snapshot and `<out>.manifest.json` |
| `db.verify` | `backup` | Verify a backup manifest, hash and integrity |
| `db.restore` | `backup`, optional `allow_live_journal` | Verify and atomically replace the database |
| `nginx.import` | `archive_path` or base64 `archive` | Import the nginx-management tables |
| `certs.import` | `archive_path` or base64 `archive` | Import the cert-store tables and metadata |
| `nginx.verify` | `archive_path` or base64 `archive` | Diff the nginx tables against the archive |
| `certs.verify` | `archive_path` or base64 `archive` | Diff the cert tables and certificate files |

```bash
# One-shot status request on the node.
printf '{"action":"db.status"}\n' | NGINX_UI_NODE_DB_ROOT=/etc/nginx-ui/module-data \
  NGINX_UI_NODE_KEY=7 NGINX_UI_NODE_DB_KEY="$(cat /etc/nginx-ui/node-db.key)" \
  ./nginx-nodedb-module
```

**Known integration gap:** the module host does not yet export
`NGINX_UI_NODE_DB_ROOT`, `NGINX_UI_NODE_KEY` or `NGINX_UI_NODE_DB_KEY`
(it exports `NGINX_UI_MODULE_DATA_DIR`), so a node currently needs a manual
wrapper that sets the three variables until node pairing supplies the node key.
The integration scripts generate such a wrapper; see
[Known gaps](./node-db-migration-plan.md#known-gaps).

**Alpine and musl nodes:** the controller binary links the CGO SQLite driver
against glibc and cannot run on an Alpine/musl node. Use the static
`nginx-nodedb-module` there (or build a static CLI), not `nginx-ui node-db`.

## Backup

### What a backup contains

The backup is a consistent snapshot of one node database, created with SQLite's
`VACUUM INTO`. Next to it, the sidecar manifest `<dest>.manifest.json` records:

| Field | Meaning |
| --- | --- |
| `format_version` | `nodedb.v1` |
| `node_key` | The node the database belongs to; a restore is refused for another key |
| `created_at` | UTC RFC 3339 creation time |
| `size` | Byte size of the backup file |
| `sha256` | SHA-256 of the whole backup file |
| `modules` | Module name to highest applied schema version at backup time (`cert-store: 2`, `nginx-management: 4` for this release) |

The backup does **not** contain:

- the node DB sealer key or the controller crypto key. Without the key, the
  sealed values (notably certificate material) cannot be decrypted;
- certificate and private-key files on disk (the shard stores their metadata in
  `cert_files`, but the files themselves are separate);
- the module data directory;
- the controller database.

Back up the key material separately and securely. An encrypted backup plus a
lost key is not a backup.

### When to back up

| Trigger | Required |
| --- | --- |
| Before any node module schema migration | Yes, every time |
| Before a key rotation | Yes, before and after |
| Before a controller image or module upgrade | Yes |
| On a schedule (daily by default) | Yes, with at least 7 days retained |
| Before node replacement or disk work | Yes, and copy it off the node first |
| Before a rollback drill | Yes; the drill also restores it |

### How to back up

```bash
nginx-ui node-db backup --data-dir /var/lib/nginx-ui --node-key 0 \
  --out /var/lib/nginx-ui/node-db-backups/node.db.$(date -u +%Y%m%dT%H%M%SZ).backup --json
```

On a live node prefer the module action `db.backup` (`params.out`), which runs
on the node host next to the owning process:

```bash
printf '{"action":"db.backup","params":{"out":"/var/lib/nginx-ui/node-db-backups/node.db.%s.backup"}}\n' \
  "$(date -u +%Y%m%dT%H%M%SZ)" | NGINX_UI_NODE_DB_ROOT=/etc/nginx-ui/module-data \
  NGINX_UI_NODE_KEY=7 ./nginx-nodedb-module
```

`Backup` refuses an existing destination or manifest with `ErrBackupExists`;
never overwrite a prior backup. The database and manifest are written `0600`
through a temporary file plus rename, so a crash never leaves a partial backup
under the final name. On a read-only database handle `Backup` returns
`ErrReadOnly`; the CLI opens the database read-write for backup and the module
does the same, so run the backup from the owner process, not from an inspection
copy.

### Verify and store

1. `nginx-ui node-db verify --backup <file> --json`: manifest, size, SHA-256,
   `PRAGMA integrity_check` and the per-module schema versions.
2. Compare `sha256sum <file>` with the manifest value; a mismatch is
   `ErrBackupCorrupt`.
3. Copy the pair off the node to storage with its own encryption and access
   control. Do not leave the only copy next to the database.
4. Apply retention: keep the last 7 daily backups plus the last pre-change
   backup of each phase; never rotate away the pre-change copy during a change
   window.
5. Record the backup path, hash, size, node key and schema versions in the
   change log.

## Restore

Restore replaces the whole database. There is no partial or per-table restore;
a module's data is restored by restoring the node snapshot.

1. Announce the window and stop every writer on the node. Confirm that no node
   process or cron writer uses the file.
2. Verify the backup and check the target:
   `nginx-ui node-db verify --backup <file> --json`, then
   `nginx-ui node-db restore --data-dir <data> --node-key <key> --backup <file> --json`.
3. `restore` verifies the manifest, hash and integrity again, rejects a
   mismatched node key, replaces the destination atomically (temp file,
   `fsync`, rename, `0600`) and then reopens it read-only for an integrity
   check. A destination with a non-empty `-wal` or `-journal` sidecar is
   refused with `ErrBackupLiveJournal`; stop the writers instead of using
   `--allow-live-journal`. The guard cannot see a missing or zero-length
   sidecar, so verify the processes independently.
4. Confirm the restored versions: the current release must report
   `cert-store: 2` and `nginx-management: 4`, plus `integrity: ok`.
5. Fix permissions if the file was copied by hand: directory `0700`, database
   `0600`, owned by the node user.
6. Start the node and run the [rollback verification
   table](./node-db-rollback.md#verification): row counts, `uid` sets,
   certificate decrypt, `nginx -t` and reload.
7. Test the restore quarterly on a copy, not on the production database. A
   backup is unverified until a restore has succeeded.

The node module equivalent is the `db.restore` action with `params.backup` and
optional `params.allow_live_journal`.

## Node replacement

The node key is the identity recorded in `nodedb_meta`. There is no re-key
command, so the safe replacement keeps the same controller node record and the
same key.

### Same node key (preferred)

1. Back up the old node and copy the pair off the host.
2. Install the controller node with the same node record and key; do not delete
   and re-create the node entry.
3. Restore the backup into the new host's node-db directory with
   `nginx-ui node-db restore` (or the `db.restore` action); the manifest node
   key must match.
4. Copy the certificate and private-key files to the same paths; the shard
   stores paths and metadata, not the files themselves.
5. Fix ownership and modes, start the node, run the verification table.

### New node key (identity change)

A database whose recorded key differs from the new key is refused with
`ErrNodeKeyMismatch` (and a restore whose manifest key differs is refused by
the CLI/module). A new key therefore starts an empty database, and the records
must come from an explicit export/import, not from promoting the old file.

| Step | Action | Notes |
| --- | --- | --- |
| 1 | Back up and archive the old node database | Keep it until the new node is verified |
| 2 | Export the records that must survive | `nginx-ui node-db export`; a filtered export needs `--node-key` and may need `--include-local` |
| 3 | Export certificate material through a secrets-granted action | Private keys never travel through the controller; re-import on the new node or re-issue |
| 4 | Register the new node and import | `nginx-ui node-db import`; uids are deterministic from the controller ids, so the same archive keeps the same `uid` values |
| 5 | Verify with `nginx-ui node-db verify-import` | Compare counts, hashes, `uid` sets and fingerprints |
| 6 | Keep the old database and node record for one release | It is the rollback path for the identity change |

If the old and new node must appear as the same logical node to the controller,
the controller node record (and the node key) must be preserved. A new key is a
new node for every purpose.

## Key rotation

Three different keys are involved; do not conflate them.

| Key | Protects | Rotation status |
| --- | --- | --- |
| Node DB sealer (AES-256-GCM, envelope `nodedb:v1:`) | Sealed values in the node database, notably `certificates.sealed_material` | No rotation command; re-sealing every value is a controlled manual operation |
| Controller crypto key (`json[aes]` serializer) | Encrypted controller columns such as the certificate store pilots and the export decryption | Treat as immutable; rotating it requires re-encrypting every encrypted column |
| Backup/archive encryption (operator) | Backup files, manifests and plaintext `--with-secrets` archives at rest | Rotate with the storage system; keep the old key until the old files expire |

### Node sealer rotation procedure (when a re-seal tool exists)

1. Back up the node database and verify it.
2. Stop every writer.
3. Open the database with the old sealer; read and decrypt every sealed value.
4. Re-encrypt each value with the new sealer and write it in one transaction.
5. Update the configured key (`--key-file` or `NGINX_UI_NODE_DB_KEY`), start the
   node and verify that a certificate material read succeeds.
6. Keep the old key until one successful backup/restore cycle has passed, then
   destroy it.

There is no re-seal command yet. Until one exists, do not rotate the node
sealer: a changed key makes the existing sealed values fail with `ErrDecrypt`,
and the certificate material is unrecoverable. Plan a re-seal tool with the
Phase 3 certificate work.

The node module reads its key from `NGINX_UI_NODE_DB_KEY`; the CLI reads it
from `--key-file`. Never store a key in the database it protects, in a
repository, or in a backup manifest. Deliver it with the deployment secret
mechanism and restrict it to the node user.

`--with-secrets` archives are **plaintext key material** in a `0600` file. Move
them over an encrypted channel, delete them after import, and never leave one in
a shared directory.

## Offline nodes

A node is offline when the controller cannot reach its module API. Offline is a
normal state, not an error to hide.

| State | Controller behavior | Operator action |
| --- | --- | --- |
| Reachable | Reads and writes go through the module | Normal operation |
| Unreachable, last known data available | The aggregate shows the last known state with an age; writes are refused | Check the node, the network and the credential; do not edit a stale copy |
| Unreachable and no cached state | The capability is unavailable; the page hides or disables the feature | Restore reachability; never fall back to the controller tables |
| Node replaced while offline | The controller sees a different instance or a key mismatch | Follow [Node replacement](#node-replacement); never promote another node's file |

Rules:

- No controller-side write queue for node records. Phase 4 introduces explicit,
  idempotent tasks with retry; until then a write to an offline node fails and
  is not silently stored.
- Never copy a node database to another host to "keep it available" while the
  node is down. Two writers are worse than downtime.
- The node module opens no listener and serves one request per process; an
  offline node is a transport failure at the controller, not a queue.
- Keep backups fresh before any maintenance that can take the node offline.
- On reconnect, run `db.status` and verify `nodedb.Version` and the applied
  migration list before accepting writes; an interrupted upgrade can leave the
  node behind.
- A certificate renewal or sync task that targeted an offline node is retried
  with its idempotency key (Phase 4); do not re-issue a new certificate to
  compensate for a failed delivery.

## Integrity and health

| Signal | Meaning | Action |
| --- | --- | --- |
| `ErrNodeKeyMismatch` | The database belongs to another node key | Do not override; restore the correct key's backup |
| `ErrChecksumMismatch` | A module migration changed after it was applied | Restore the backup; never edit `nodedb_migrations` by hand |
| `status` reports `integrity` other than `ok` | Corruption | Restore the last verified backup; preserve the corrupt file for analysis |
| `ErrBackupCorrupt` or `ErrBackupManifest` | The backup is tampered, truncated or missing its manifest | Use the next verified backup; investigate the storage |
| `ErrBackupLiveJournal` | A sidecar with data is present | Stop the writers, then retry; only then consider `--allow-live-journal` |
| Frequent busy timeouts | A second writer or a long transaction | Find the second process; keep transactions short |
| WAL grows without bound | A reader holds a snapshot, or checkpoints fail | Restart the node; ensure readers close their transactions |
| Disk almost full | Backup or WAL cannot write | Free space; a full disk can corrupt the WAL |

Read-only inspection always uses a copy:

```bash
cp node.db /tmp/node-copy.db
sqlite3 /tmp/node-copy.db "PRAGMA integrity_check;"
```

`nginx-ui node-db status` already opens the live database read-only and runs the
full check; `verify --data-dir ... --node-key ...` adds the same check for a
backup plus the live database.

## Routine schedule

| Frequency | Task |
| --- | --- |
| Daily | `node-db backup` + `verify`, off-node copy, retention check |
| Weekly | Check disk, WAL and backup age; review failed module actions and key-decrypt errors |
| Monthly | Restore one backup to a scratch copy and run `status`; review permissions |
| Per change | Backup, verify, record versions; run the relevant checklist in the [rollback runbook](./node-db-rollback.md) |
| Quarterly | Full restore drill and the 30-minute rollback drill |

## Security

- Private keys and certificate material never leave the node; the controller
  receives metadata. A secrets-granted module action is the only path to the
  material and it is audited.
- Backups and `--with-secrets` archives contain sealed material or plaintext
  private keys; treat both as secrets, encrypt at rest and restrict them to the
  node operator.
- The node key is a path element; the library rejects separators and traversal
  elements. Never build a database path from untrusted input.
- The controller never opens, copies or parses a node database; see the
  ownership contract for the prohibited list.
- Run the node with the least privilege that can write nginx configuration and
  signal nginx; do not grant the node user access to the controller's data
  directory.
- Do not log sealed values, keys or private key material. Module actions log
  identifiers and outcomes only.
- The CLI is a full controller build (CGO/glibc); do not deploy it to an
  Alpine/musl node just to run node-db commands.

## Quick reference

| Task | Command | Expected |
| --- | --- | --- |
| Initialize | `node-db init --data-dir D --node-key K` | Exit 0, `created: true`, six migrations, integrity ok |
| Migrate | `node-db migrate --data-dir D --node-key K` | Exit 0, idempotent |
| Status | `node-db status --data-dir D --node-key K --json` | Exit 0, modules `cert-store: 2`, `nginx-management: 4` |
| Back up | `node-db backup --data-dir D --node-key K --out F` | `F` and `F.manifest.json`, both `0600` |
| Verify | `node-db verify --backup F [--data-dir D --node-key K]` | Exit 0 |
| Restore | `node-db restore --data-dir D --node-key K --backup F` | Exit 0, integrity ok |
| Export | `node-db export --config C --out F` | `node-db-export/v1` archive, `0600` |
| Import | `node-db import --in F --data-dir D --node-key K` | Exit 0, idempotent |
| Verify import | `node-db verify-import --in F --data-dir D --node-key K` | Exit 0 only when there is no diff |
| Node status | module action `db.status` | JSON `ok: true` |

## nginx-management node module

Runtime nodes can execute the nginx-management record and file surface on the
node itself through the `nginx-management-node` module (Phase 2). The module
is installed on first use by the controller, seeds its database from the
controller records, and then serves the nginx-management HTTP surface.

| Item | Value |
| --- | --- |
| Module | `nginx-management-node` (worker, artifact `nginx-management-node-module`) |
| Database | `<NGINX_UI_NODE_DB_ROOT>/<node-key>/nginx-management.db`, directory `0700`, file `0600`; the local full core uses node key `0`, so the file is `<data>/module-data/0/nginx-management.db` |
| Actions | `http`, `db.seed`, `db.status`, `db.reset` (debug only) |
| Controller dispatch | claimed nginx-management prefixes for a runtime node, after seed |
| Missing module | The feature is unavailable (409 with the module name); the controller artifact and its tables are never a fallback |
| Stays controller-side | HTTPS onboarding, auto-cert enrolment, certificate import, ingress, WebSockets |
| Artifact size | about 80 MB; raise the agent `max_body_bytes` (for example 128 MiB) before installing |

The local full core is the local node: the controller host executes its own
nginx-management record and file surface through the same module and the same
database layout (node key `0`). A missing module makes the surface unavailable;
there is no controller artifact fallback. Dispatched local requests write the
node files and the node database, not the controller tables.

The module database is separate from the `node.db` the shard tooling owns:
the relocated handlers still use their transitional GORM schema and cannot
share a file with `internal/nodedb/nginxshard`. Both files live under the same
node-key directory until the shard cutover. Dispatched requests never write the
controller database; the controller records remain the seed source and the
source for certificate and ingress policy.

## References

- [Node Database Ownership Contract](./node-db-ownership.md): invariants,
  ownership, external IDs and forbidden controller operations.
- [Node Database Rollback Runbook](./node-db-rollback.md): the read-only
  transition, restore procedures and the 30-minute drill.
- [Node Database Schema Snapshot (Phase 0)](./node-db-schema-snapshot.md): the
  frozen schema, its hash and the landed node shard tables.
- [Per-Node Database and Node-Owned Module Migration Plan](./node-db-migration-plan.md):
  phases, status and known gaps.
- [Node DB Integration Baseline](./node-db-integration-baseline.md): the
  observed local Docker and remote-node evidence.
- `internal/cmd/nodedb.go`, `internal/cmd/nodedb_legacy.go`,
  `cmd/nginx-nodedb-module`: the CLI and the node action implementation.
- `internal/nodedb`, `internal/nodedb/nginxshard`,
  `internal/nodedb/certshard`, `internal/nodedbshards`: the foundation, the
  shards and the single registration point.
- [Headless Core Node](./agent-node.md) and
  [Core Migration Notes](./core-migration.md): the agent data directories and
  environment variables.
