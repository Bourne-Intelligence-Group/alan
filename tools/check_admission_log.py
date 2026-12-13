#!/usr/bin/env python3
"""E6: independent admission-log checker for alan stores (formats 110-119).

Ported from alan-research docs/foundational/phase2e/tools/check_admission_log.py
at fe78de10, with alan's numbers and lineage markers
(docs/releases/format-registry.md, "Admission log") and one addition: an
asset-scoped line's store record also binds metadata.asset_scope_digest.
It recomputes the log from the format (research 02-format.md §3), shares no
code with internal/executor and uses only the Python standard library.

It checks what 02-format §3.5-§3.7 say Replay must check about the log: the
version and lineage gate, the profile, contiguous positions, previous and chain
values, every record digest recomputed from the rows it covers, the head, the
bijection between covered rows and records, the format records that explain a
promotion, migrated/admitted origins, and the downgrade rule. It does not
re-run programs: Part I's recomputation is Replay's job, and E6 is about the
digests and chain (00-contract E6).

Usage:
  check_admission_log.py STORE.sqlite            # one store, prints a verdict
  check_admission_log.py --compare DIR           # every DIR/*.sqlite against
                                                 # the Replay verdict DIR/*.json
  check_admission_log.py --mutate DIR            # negative control: change each
                                                 # logged cell of each accepted store
"""

import argparse
import hashlib
import json
import os
import shutil
import sqlite3
import sys
import tempfile

RECORD_TAG = "alan/admission-record/v1"
CHAIN_TAG = "alan/admission-chain/v1"
SEED_TAG = "alan/admission-seed/v1"

# alan's registry, "Admission log (110-119)". Looked up, never computed.
LINEAGE = {
    110: "alan/ordinary/log-v1",
    111: "alan/composition-v2/log-v1",
    112: "alan/reconciliation-v2/log-v1",
    113: "alan/ordinary/log-v1+receipt-conflict",
    114: "alan/composition-v2/log-v1+receipt-conflict",
    115: "alan/reconciliation-v2/log-v1+receipt-conflict",
    116: "alan/scoped-ordinary/log-v1",
    117: "alan/scoped-ordinary/log-v1+receipt-conflict",
    118: "alan/scoped-composition-v2/log-v1",
    119: "alan/scoped-composition-v2/log-v1+receipt-conflict",
}
PROMOTES = {110: 113, 111: 114, 112: 115, 116: 117, 118: 119}
# Asset-scoped lines: their store record binds metadata.asset_scope_digest.
SCOPED = {116, 117, 118, 119}
ADMISSION_TABLES = ("admission_profile", "admission_log", "admission_head", "admission_anchors")


class Reject(Exception):
    """The store fails the check. The message names what failed."""


def field(value):
    """02-format §3.4: presence byte, then 8-byte big-endian length and bytes."""
    if value is None:
        return b"\x00"
    if isinstance(value, bool):
        raise TypeError("bool is not a store value")
    if isinstance(value, int):
        raw = value.to_bytes(8, "big", signed=True)
    elif isinstance(value, str):
        raw = value.encode("utf-8")
    elif isinstance(value, (bytes, bytearray, memoryview)):
        raw = bytes(value)
    else:
        raise TypeError(f"unexpected store value {type(value).__name__}")
    return b"\x01" + len(raw).to_bytes(8, "big") + raw


def enc(*values):
    return b"".join(field(v) for v in values)


def sha(data):
    return hashlib.sha256(data).digest()


def go_json(value):
    """Canonical JSON as Go's encoding/json writes it (HTML-safe escaping)."""
    text = json.dumps(value, separators=(",", ":"), ensure_ascii=False)
    for ch, esc in (("&", "\\u0026"), ("<", "\\u003c"), (">", "\\u003e"), (" ", "\\u2028"), (" ", "\\u2029")):
        text = text.replace(ch, esc)
    return text


def tables(db):
    return {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}


def columns(db, table):
    return [r[1] for r in db.execute(f"PRAGMA table_info({table})")]


def one(db, query, args=()):
    rows = db.execute(query, args).fetchall()
    if len(rows) > 1:
        raise Reject(f"more than one row for {query!r}")
    return rows[0] if rows else None


def nested(db, table, cols, where, args):
    """A nested row: enc of the named columns, or None when the row is absent."""
    if table not in tables(db):
        return None
    row = one(db, f"SELECT {', '.join(cols)} FROM {table} WHERE {where}", args)
    return None if row is None else enc(*row)


def whole_row(db, table):
    if table not in tables(db):
        return None
    cols = columns(db, table)
    row = one(db, f"SELECT {', '.join(cols)} FROM {table}")
    return None if row is None else enc(*row)


def check(path):
    """Return a report dict; raise Reject when the store fails."""
    db = sqlite3.connect(path)
    try:
        return _check(db)
    finally:
        db.close()


def _check(db):
    have = tables(db)
    meta_cols = columns(db, "metadata")
    user_version = db.execute("PRAGMA user_version").fetchone()[0]
    version = one(db, "SELECT schema_version FROM metadata WHERE singleton=1")[0]
    present = [t for t in ADMISSION_TABLES if t in have]

    # Gate (§3.6, §3.7).
    if version not in LINEAGE:
        if present:
            raise Reject(f"format {version}: admission tables present in a format without a log (downgrade, §3.6)")
        if "lineage" in meta_cols:
            raise Reject(f"format {version}: lineage column present outside 110-119 (§3.7)")
        return {"scope": "no-log", "format": version}
    if user_version != version:
        raise Reject(f"version: user_version {user_version} != schema_version {version}")
    if "lineage" not in meta_cols:
        raise Reject(f"version: format {version} has no lineage marker")
    semantics, key_version, namespace, lineage = one(
        db, "SELECT semantics, key_version, namespace, lineage FROM metadata WHERE singleton=1")
    if LINEAGE[version] != lineage:
        raise Reject(f"version: format {version} with lineage {lineage!r}")
    if len(present) != len(ADMISSION_TABLES):
        raise Reject(f"admission: tables missing: {sorted(set(ADMISSION_TABLES) - set(present))}")

    # Profile.
    prof = one(db, "SELECT algorithm, record_tag, chain_tag, seed, migration_boundary FROM admission_profile WHERE singleton=1")
    if prof is None:
        raise Reject("admission: no profile")
    algorithm, record_tag, chain_tag, seed, boundary = prof
    if (algorithm, record_tag, chain_tag) != ("sha-256", RECORD_TAG, CHAIN_TAG):
        raise Reject(f"admission: unrecognised profile {algorithm!r} {record_tag!r} {chain_tag!r}")

    log = db.execute("SELECT position, kind, ref, digest, previous, chain, origin FROM admission_log ORDER BY position").fetchall()
    head = one(db, "SELECT length, chain FROM admission_head WHERE singleton=1")
    if head is None:
        raise Reject("admission: no head")

    # Positions contiguous from 1.
    for i, rec in enumerate(log, start=1):
        if rec[0] != i:
            raise Reject(f"admission: position {rec[0]} where {i} was expected")

    # Format records explain every version change since creation (§3.3, §3.7).
    formats = [r for r in log if r[1] == "format"]
    if formats:
        first = json.loads(formats[0][2])
        creation = (first[0], None)
    else:
        creation = (version, lineage)
    # The creation lineage is the line's unpromoted marker.
    creation = (creation[0], LINEAGE.get(creation[0]))
    walk = creation
    for rec in formats:
        old, new = json.loads(rec[2])
        if old != walk[0] or PROMOTES.get(old) != new:
            raise Reject(f"format: record at position {rec[0]} changes {old}->{new} from {walk[0]}")
        walk = (new, LINEAGE[new])
    if walk != (version, lineage):
        raise Reject(f"format: version {version}/{lineage} is not explained by the format records")

    # Seed (§3.4).
    if bytes(seed) != sha(enc(SEED_TAG, namespace, creation[0])):
        raise Reject("admission: seed does not recompute")

    # Covered rows, by kind and canonical ref.
    covered = {}

    def cover(kind, ref, fields):
        key = (kind, go_json(ref))
        if key in covered:
            raise Reject(f"admission: duplicate covered row {kind} {key[1]}")
        covered[key] = fields

    scopes = None
    if creation[0] in SCOPED:
        if "asset_scope_digest" not in meta_cols:
            raise Reject(f"admission: format {creation[0]} has no asset scope digest")
        scopes = enc(one(db, "SELECT asset_scope_digest FROM metadata WHERE singleton=1")[0])
    store_fields = [creation[0], semantics, key_version, namespace, creation[1],
                    whole_row(db, "composition_profile"), whole_row(db, "reconciliation_profile"), scopes]
    cover("store", [], store_fields)
    if "composition_bindings" in have:
        for bid, inv, desc in db.execute("SELECT id, invocation_id, descriptor FROM composition_bindings"):
            cover("binding", [bid], [bid, inv, desc])
    for subject, generation, program_id, initial in db.execute("SELECT subject, generation, program_id, initial FROM runs"):
        origin = nested(db, "run_origins", ["kind", "operation_id", "predecessor_generation", "descriptor"],
                        "subject=? AND generation=?", (subject, generation))
        member = nested(db, "composition_members", ["invocation_id", "root_id", "member", "descriptor"],
                        "subject=? AND generation=?", (subject, generation))
        cover("run", [subject, generation], [subject, generation, program_id, initial, origin, member])
    for oid, subject, generation, desc in db.execute("SELECT id, subject, generation, descriptor FROM observations"):
        cover("observation", [oid], [oid, subject, generation, desc])
    for row in db.execute("SELECT subject, generation, sequence, epoch, source_revision, selected_observation, successor, intents FROM history"):
        cover("commit", [row[0], row[1], row[2]], list(row))
    for rec in formats:
        old, new = json.loads(rec[2])
        cover("format", [old, new], [old, new, LINEAGE[old], LINEAGE[new]])

    # Records: previous, chain, digest, origin, bijection.
    previous = bytes(seed)
    seen = set()
    for position, kind, ref, digest, prev, chain, origin in log:
        where = f"position {position} ({kind} {ref})"
        if position == 1 and kind != "store":
            raise Reject(f"admission: {where}: position 1 is not the store record")
        if bytes(prev) != previous:
            raise Reject(f"admission: {where}: previous does not match the preceding chain")
        if bytes(chain) != sha(enc(chain_tag, position, previous, bytes(digest))):
            raise Reject(f"admission: {where}: chain does not recompute")
        try:
            canonical = go_json(json.loads(ref))
        except ValueError:
            raise Reject(f"admission: {where}: ref is not JSON")
        if canonical != ref:
            raise Reject(f"admission: {where}: ref is not canonical")
        fields = covered.get((kind, ref))
        if fields is None:
            raise Reject(f"admission: {where}: covers no row")
        if (kind, ref) in seen:
            raise Reject(f"admission: {where}: second record for one row")
        seen.add((kind, ref))
        if bytes(digest) != sha(enc(record_tag, kind, ref, *fields)):
            raise Reject(f"admission: {where}: digest does not recompute from the covered row")
        want = "migrated" if boundary is not None and position <= boundary else "admitted"
        if origin != want:
            raise Reject(f"admission: {where}: origin {origin}, want {want}")
        previous = bytes(chain)
    missing = sorted(set(covered) - seen)
    if missing:
        kind, ref = missing[0]
        raise Reject(f"admission: {kind} {ref} has no record ({len(missing)} unlogged)")
    if head[0] != len(log) or bytes(head[1]) != previous:
        raise Reject(f"admission: head ({head[0]}) does not match the last record ({len(log)})")
    if boundary is not None and boundary > len(log):
        raise Reject("admission: migration boundary beyond the log")
    anchors = db.execute("SELECT count(*) FROM admission_anchors").fetchone()[0]
    return {"scope": "log", "format": version, "length": len(log),
            "migration_boundary": 0 if boundary is None else boundary, "unverified_anchors": anchors}


def verdict(path):
    # Work on a private copy so the export is never modified (WAL recovery).
    with tempfile.TemporaryDirectory() as tmp:
        copy = os.path.join(tmp, "store.sqlite")
        for suffix in ("", "-wal", "-shm"):
            if os.path.exists(path + suffix):
                shutil.copyfile(path + suffix, copy + suffix)
        try:
            return {"accepted": True, **check(copy)}
        except Reject as e:
            return {"accepted": False, "reason": str(e)}


def compare(directory):
    rows, disagreements, out_of_scope = [], [], 0
    for name in sorted(os.listdir(directory)):
        if not name.endswith(".sqlite"):
            continue
        base = os.path.join(directory, name[: -len(".sqlite")])
        with open(base + ".json", encoding="utf-8") as f:
            replay = json.load(f)
        mine = verdict(os.path.join(directory, name))
        if mine.get("scope") == "no-log":
            out_of_scope += 1
            continue
        agree = mine["accepted"] == replay["accepted"]
        if agree and mine["accepted"]:
            agree = mine["length"] == replay.get("length") and mine["migration_boundary"] == replay.get("migration_boundary")
        rows.append((name, replay["accepted"], mine["accepted"], agree))
        if not agree:
            disagreements.append({"store": name, "replay": replay, "checker": mine})
    accepted = sum(1 for r in rows if r[1])
    print(json.dumps({"compared": len(rows), "replay_accepted": accepted, "replay_rejected": len(rows) - accepted,
                      "out_of_scope_no_log": out_of_scope, "disagreements": len(disagreements)}, indent=2))
    for d in disagreements:
        print(json.dumps(d, indent=2))
    return 1 if disagreements else 0


# 02-format §3.3: columns excluded from the digests. Changing one must not
# make the log check fail (Replay checks them by other means).
MUTABLE = {("runs", "epoch"), ("runs", "sequence"), ("runs", "projection"), ("observations", "consumed_sequence")}
MUTATED_TABLES = ("metadata", "composition_profile", "reconciliation_profile", "composition_bindings",
                  "runs", "run_origins", "composition_members", "observations", "history")


def changed(value):
    if isinstance(value, int):
        return value + 1
    if isinstance(value, str):
        return value + "x"
    if isinstance(value, (bytes, bytearray)):
        b = bytearray(value)
        if b:
            b[-1] ^= 1
        else:
            b.append(0)
        return bytes(b)
    return None


def replay_accepts(binary, path):
    """Run the executor's own Replay (cmd/alan replay) on a store; used only to
    compare verdicts, never to compute anything here."""
    import subprocess
    r = subprocess.run([binary, "replay", "--db", path], capture_output=True, text=True)
    return r.returncode == 0, r.stderr.strip()


def mutate(directory, replay_binary=None):
    """Change one cell at a time in each accepted digest store; the checker must
    reject every change to a logged cell and accept every change to a §3.3 cell."""
    counts = {"stores": 0, "logged_cells": 0, "logged_rejected": 0, "mutable_cells": 0, "mutable_accepted": 0, "schema_refused": 0}
    surprises = []
    for name in sorted(os.listdir(directory)):
        if not name.endswith(".sqlite"):
            continue
        src = os.path.join(directory, name)
        base = verdict(src)
        if not base["accepted"] or base.get("scope") != "log":
            continue
        counts["stores"] += 1
        with tempfile.TemporaryDirectory() as tmp:
            pristine = os.path.join(tmp, "pristine.sqlite")
            for suffix in ("", "-wal", "-shm"):
                if os.path.exists(src + suffix):
                    shutil.copyfile(src + suffix, pristine + suffix)
            db = sqlite3.connect(pristine)
            db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            cells = []
            for table in MUTATED_TABLES:
                if table not in tables(db):
                    continue
                for col in columns(db, table):
                    if table == "metadata" and col in ("singleton", "schema_version", "lineage"):
                        continue  # the gate, checked separately
                    for rowid, value in db.execute(f"SELECT rowid, {col} FROM {table}"):
                        if value is not None:
                            cells.append((table, col, rowid, value))
            db.close()
            for table, col, rowid, value in cells:
                work = os.path.join(tmp, "work.sqlite")
                shutil.copyfile(pristine, work)
                db = sqlite3.connect(work)
                try:
                    db.execute(f"UPDATE {table} SET {col}=? WHERE rowid=?", (changed(value), rowid))
                    db.commit()
                except sqlite3.IntegrityError:
                    counts["schema_refused"] += 1  # SQLite's own constraints refuse this change
                    continue
                finally:
                    db.close()
                try:
                    check(work)
                    accepted = True
                except Reject:
                    accepted = False
                if replay_binary:
                    replay_ok, err = replay_accepts(replay_binary, work)
                    key = "replay_agrees" if replay_ok == accepted else "replay_differs"
                    counts[key] = counts.get(key, 0) + 1
                    if replay_ok != accepted and (table, col) not in MUTABLE:
                        surprises.append(f"{name}: {table}.{col} rowid {rowid}: checker accepted={accepted}, Replay accepted={replay_ok} {err[:120]}")
                    elif replay_ok != accepted:
                        counts["mutable_replay_rejects"] = counts.get("mutable_replay_rejects", 0) + 1
                if (table, col) in MUTABLE:
                    counts["mutable_cells"] += 1
                    counts["mutable_accepted"] += accepted
                    if not accepted:
                        surprises.append(f"{name}: mutable {table}.{col} rejected")
                else:
                    counts["logged_cells"] += 1
                    counts["logged_rejected"] += not accepted
                    if accepted:
                        surprises.append(f"{name}: logged {table}.{col} rowid {rowid} accepted")
    print(json.dumps({**counts, "surprises": len(surprises)}, indent=2))
    for s_ in surprises[:50]:
        print(s_)
    return 1 if surprises else 0


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("path")
    ap.add_argument("--compare", action="store_true", help="compare every store in PATH with its Replay verdict")
    ap.add_argument("--mutate", action="store_true", help="negative control over every accepted store in PATH")
    ap.add_argument("--replay", metavar="ALAN", help="with --mutate, also run ALAN replay --db on every mutated store")
    args = ap.parse_args()
    if args.compare:
        return compare(args.path)
    if args.mutate:
        return mutate(args.path, args.replay)
    v = verdict(args.path)
    print(json.dumps(v, indent=2))
    return 0 if v["accepted"] else 1


if __name__ == "__main__":
    sys.exit(main())
