#!/usr/bin/env python3
"""Maintain the agent release manifest (<AgentReleaseDir>/manifest.json).

The controller serves standalone-agent upgrades from a local release directory
(design/certs-logs-upgrade.md §4.2). This tool is the only writer of that
directory's manifest: it merges a freshly built artifact into the existing
manifest (upsert by (version, os, arch, variant), keeping unrelated entries) and
verifies that every advertised size/sha256 still matches the file on disk.

It uses the Python standard library only, so it runs on build hosts that have no
third-party packages installed.

Usage (merge a build, matching design §4.2.3):

  agent-manifest.py --dir dist/agent-releases --version v3.0.6+agent.202612051200 \
      --channel stable --os linux --arch arm64 --variant "" \
      --file nginx-ui-agent-linux-arm64 --size 7077888 --sha256 <64 hex> \
      --commit acc78497 [--built-at 2026-12-05T11:58:00Z] \
      [--notes-file notes/v3.0.6+agent.202612051200.md]

Usage (verify a release directory, e.g. from dev-docker.sh):

  agent-manifest.py --verify --dir /path/to/agent-releases

--os is required when merging and must be linux or windows; --verify checks
the os recorded in every entry (a windows artifact is normally named *.exe).
"""

import argparse
import datetime
import hashlib
import json
import os
import re
import sys

SCHEMA = 1
CHANNELS = ("stable", "prerelease", "dev")
OS_CHOICES = ("linux", "windows")
VERSION_RE = re.compile(r"^v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
MAX_VERSION_LEN = 64
# design §4.2.2: a release artifact is between 1 MiB and 64 MiB.
MIN_SIZE = 1 << 20
MAX_SIZE = 64 << 20


def fail(message):
    print("!! agent-manifest: %s" % message, file=sys.stderr)
    sys.exit(1)


def utc_now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def is_iso8601(value):
    if not isinstance(value, str) or not value.endswith("Z"):
        return False
    try:
        datetime.datetime.strptime(value, "%Y-%m-%dT%H:%M:%SZ")
    except ValueError:
        return False
    return True


def resolve_release_file(root, name):
    """Return (manifest-relative path, absolute path), rejecting escapes."""
    if not name:
        fail("--file must not be empty")
    if os.path.isabs(name):
        fail("--file must be relative to the release directory: %s" % name)
    normalized = os.path.normpath(name)
    if normalized == ".." or normalized.startswith(".." + os.sep):
        fail("--file must not escape the release directory: %s" % name)
    if normalized != name:
        # Keep the manifest free of ./ and a/../b spellings.
        fail("--file must be a clean relative path: %s" % name)
    root_real = os.path.realpath(root)
    full = os.path.realpath(os.path.join(root_real, normalized))
    try:
        inside = os.path.commonpath([full, root_real]) == root_real
    except ValueError:
        inside = False
    if not inside:
        fail("--file escapes the release directory: %s" % name)
    return normalized, full


def file_size_and_sha256(path):
    digest = hashlib.sha256()
    size = 0
    with open(path, "rb") as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b""):
            digest.update(chunk)
            size += len(chunk)
    return size, digest.hexdigest()


def validate_entry(root, entry, where):
    """Validate one manifest entry against the release directory."""
    if not isinstance(entry, dict):
        fail("%s: release entry is not an object" % where)
    version = entry.get("version")
    if not isinstance(version, str) or not VERSION_RE.match(version):
        fail("%s: invalid version %r" % (where, version))
    if len(version) > MAX_VERSION_LEN:
        fail("%s: version is longer than %d characters" % (where, MAX_VERSION_LEN))
    if entry.get("channel") not in CHANNELS:
        fail("%s: invalid channel %r (want one of %s)" % (where, entry.get("channel"), ", ".join(CHANNELS)))
    for field in ("os", "arch"):
        value = entry.get(field)
        if not isinstance(value, str) or not value.strip():
            fail("%s: %s must be a non-empty string" % (where, field))
    entry_os = entry.get("os")
    if entry_os not in OS_CHOICES:
        fail("%s: invalid os %r (want one of %s)" % (where, entry_os, ", ".join(OS_CHOICES)))
    variant = entry.get("variant", "")
    if not isinstance(variant, str):
        fail("%s: variant must be a string" % where)
    file_name = entry.get("file")
    if not isinstance(file_name, str):
        fail("%s: file must be a string" % where)
    rel_path, full_path = resolve_release_file(root, file_name)
    if not os.path.isfile(full_path):
        fail("%s: release file does not exist or is not a regular file: %s" % (where, rel_path))
    actual_size, actual_sha = file_size_and_sha256(full_path)

    size = entry.get("size")
    if not isinstance(size, int) or isinstance(size, bool):
        fail("%s: size must be an integer" % where)
    if size != actual_size:
        fail("%s: size mismatch for %s (manifest %d, file %d)" % (where, rel_path, size, actual_size))
    if not (MIN_SIZE <= actual_size <= MAX_SIZE):
        fail(
            "%s: size %d is outside the allowed %d..%d bytes range for %s"
            % (where, actual_size, MIN_SIZE, MAX_SIZE, rel_path)
        )

    sha = entry.get("sha256")
    if not isinstance(sha, str) or not SHA256_RE.match(sha):
        fail("%s: sha256 must be 64 lowercase hex characters" % where)
    if sha != actual_sha:
        fail("%s: sha256 mismatch for %s (manifest %s, file %s)" % (where, rel_path, sha, actual_sha))

    built_at = entry.get("built_at")
    if built_at is not None and not is_iso8601(built_at):
        fail("%s: built_at must be RFC3339 UTC (YYYY-MM-DDTHH:MM:SSZ), got %r" % (where, built_at))
    if entry.get("commit") is not None and not isinstance(entry.get("commit"), str):
        fail("%s: commit must be a string" % where)
    notes = entry.get("notes_file")
    if notes:
        if not isinstance(notes, str):
            fail("%s: notes_file must be a string" % where)
        _, notes_path = resolve_release_file(root, notes)
        if not os.path.isfile(notes_path):
            fail("%s: notes_file does not exist: %s" % (where, notes))
    return rel_path, actual_size, actual_sha


def load_manifest(root):
    path = os.path.join(root, "manifest.json")
    if not os.path.exists(path):
        return {"schema": SCHEMA, "generated_at": utc_now(), "releases": []}, path
    try:
        with open(path, encoding="utf-8") as handle:
            manifest = json.load(handle)
    except (OSError, ValueError) as exc:
        fail("cannot read %s: %s" % (path, exc))
    if not isinstance(manifest, dict):
        fail("%s: manifest root must be an object" % path)
    if manifest.get("schema") != SCHEMA:
        fail("%s: unsupported schema %r (want %d)" % (path, manifest.get("schema"), SCHEMA))
    releases = manifest.get("releases")
    if not isinstance(releases, list):
        fail("%s: releases must be a list" % path)
    if not is_iso8601(manifest.get("generated_at")):
        fail("%s: generated_at must be RFC3339 UTC" % path)
    return manifest, path


def write_manifest(path, manifest):
    directory = os.path.dirname(path) or "."
    os.makedirs(directory, exist_ok=True)
    payload = json.dumps(manifest, indent=2, ensure_ascii=False) + "\n"
    tmp_path = os.path.join(directory, ".manifest.json.tmp-%d" % os.getpid())
    try:
        with open(tmp_path, "w", encoding="utf-8") as handle:
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_path, path)
    finally:
        if os.path.exists(tmp_path):
            try:
                os.unlink(tmp_path)
            except OSError:
                pass


def parse_args(argv):
    parser = argparse.ArgumentParser(
        description="Merge or verify the standalone-agent release manifest.",
        formatter_class=argparse.ArgumentDefaultsHelpFormatter,
    )
    parser.add_argument("--dir", required=True, help="release directory (manifest.json lives here)")
    parser.add_argument("--verify", action="store_true", help="verify every manifest entry against disk instead of merging")
    parser.add_argument("--version", help="release version, e.g. v3.0.6+agent.202612051200")
    parser.add_argument("--channel", default="stable", choices=CHANNELS)
    parser.add_argument("--os", choices=OS_CHOICES, help="target GOOS (required when merging; linux or windows)")
    parser.add_argument("--arch", help="GOARCH of the artifact (amd64, arm64, arm, ...)")
    parser.add_argument("--variant", default="", help="ABI variant, e.g. v7 for 32-bit arm")
    parser.add_argument("--file", help="artifact path relative to --dir")
    parser.add_argument("--size", type=int, help="artifact size in bytes (checked against disk)")
    parser.add_argument("--sha256", help="artifact sha256 (checked against disk)")
    parser.add_argument("--commit", default="", help="source commit recorded in the manifest")
    parser.add_argument("--built-at", help="build timestamp (RFC3339 UTC); defaults to now")
    parser.add_argument("--notes-file", default="", help="optional release notes path relative to --dir")
    return parser.parse_args(argv)


def run_verify(root):
    manifest, path = load_manifest(root)
    releases = manifest.get("releases") or []
    for index, entry in enumerate(releases):
        validate_entry(root, entry, "%s: releases[%d]" % (path, index))
    versions = ", ".join(
        "%s/%s/%s%s"
        % (entry["version"], entry["os"], entry["arch"], ("/" + entry["variant"]) if entry.get("variant") else "")
        for entry in releases
    )
    print("manifest ok: %d release(s): %s" % (len(releases), versions or "(none)"))
    return 0


def run_upsert(root, args):
    if not args.version:
        fail("--version is required when merging (or pass --verify)")
    if not args.os:
        fail("--os is required when merging (one of: %s)" % ", ".join(OS_CHOICES))
    if not args.arch:
        fail("--arch is required when merging (or pass --verify)")
    if not args.file:
        fail("--file is required when merging (or pass --verify)")
    if not VERSION_RE.match(args.version):
        fail("invalid version %r; want vX.Y.Z or vX.Y.Z(-pre)?(+build)?" % args.version)
    if len(args.version) > MAX_VERSION_LEN:
        fail("version is longer than %d characters" % MAX_VERSION_LEN)

    os.makedirs(root, exist_ok=True)
    rel_path, full_path = resolve_release_file(root, args.file)
    if not os.path.isfile(full_path):
        fail("artifact does not exist or is not a regular file: %s" % full_path)

    actual_size, actual_sha = file_size_and_sha256(full_path)
    if not (MIN_SIZE <= actual_size <= MAX_SIZE):
        fail(
            "artifact size %d is outside the allowed %d..%d bytes range: %s"
            % (actual_size, MIN_SIZE, MAX_SIZE, rel_path)
        )
    if args.size is not None and args.size != actual_size:
        fail("--size %d does not match the artifact on disk (%d): %s" % (args.size, actual_size, rel_path))
    if args.sha256 is not None:
        if not SHA256_RE.match(args.sha256):
            fail("--sha256 must be 64 lowercase hex characters")
        if args.sha256 != actual_sha:
            fail("--sha256 does not match the artifact on disk (%s)" % actual_sha)

    manifest, path = load_manifest(root)
    releases = list(manifest.get("releases") or [])

    entry = {
        "version": args.version,
        "channel": args.channel,
        "os": args.os,
        "arch": args.arch,
        "variant": args.variant,
        "file": rel_path,
        "size": actual_size,
        "sha256": actual_sha,
        "built_at": args.built_at or utc_now(),
        "commit": args.commit,
        "notes_file": args.notes_file,
    }
    if not is_iso8601(entry["built_at"]):
        fail("--built-at must be RFC3339 UTC (YYYY-MM-DDTHH:MM:SSZ)")

    upserted = False
    merged = []
    for existing in releases:
        if (
            existing.get("version") == entry["version"]
            and existing.get("os") == entry["os"]
            and existing.get("arch") == entry["arch"]
            and existing.get("variant", "") == entry["variant"]
        ):
            merged.append(entry)
            upserted = True
        else:
            merged.append(existing)
    if not upserted:
        merged.append(entry)

    # A previous release whose binary shared this file name has just been
    # overwritten on disk, so its manifest entry can no longer be served.
    # Dropping it keeps the invariant "every entry matches a file on disk".
    pruned = []
    kept = []
    for existing in merged:
        if existing is entry:
            kept.append(existing)
            continue
        if existing.get("file") == rel_path:
            print(
                "pruned stale entry %s (file %s now holds %s)"
                % (existing.get("version"), rel_path, entry["version"]),
                file=sys.stderr,
            )
            pruned.append(existing)
            continue
        kept.append(existing)

    manifest = {
        "schema": SCHEMA,
        "generated_at": utc_now(),
        "releases": kept,
    }
    # Refuse to publish a manifest that advertises anything not on disk.
    for index, existing in enumerate(kept):
        validate_entry(root, existing, "%s: releases[%d]" % (path, index))
    write_manifest(path, manifest)

    print(
        "manifest: %s release(s) -> %s; upserted %s %s/%s%s file=%s size=%d sha256=%s"
        % (
            len(kept),
            path,
            entry["version"],
            entry["os"],
            entry["arch"],
            ("/" + entry["variant"]) if entry["variant"] else "",
            rel_path,
            actual_size,
            actual_sha,
        )
    )
    if pruned:
        print("manifest: pruned %d stale entr%s" % (len(pruned), "y" if len(pruned) == 1 else "ies"))
    return 0


def main(argv):
    args = parse_args(argv)
    root = os.path.abspath(args.dir)
    if args.verify:
        return run_verify(root)
    return run_upsert(root, args)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
