import argparse
import hashlib
import json
import sqlite3
import sys
from contextlib import closing
from pathlib import Path


def read_result(folder):
    metrics = json.loads((folder / "benchmark.json").read_text())
    if metrics.get("exit_code") != 0 or metrics.get("db_integrity") != "ok" or metrics["video"]["status"] != "ready":
        raise ValueError(f"Indexing did not complete successfully in {folder}")
    source = folder / "run.json"
    if source.is_file():
        metrics["source_sha256"] = json.loads(source.read_text()).get("source_sha256")
    database = (folder / "index.sqlite").resolve().as_uri() + "?mode=ro"
    digests = {}
    counts = {}
    with closing(sqlite3.connect(database, uri=True)) as db:
        if db.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
            raise ValueError(f"Failed SQLite integrity check in {folder}")
        if db.execute("PRAGMA foreign_key_check").fetchone() is not None:
            raise ValueError(f"Broken SQLite references in {folder}")
        row = db.execute("SELECT status, duration FROM videos WHERE id=?", (metrics["video"]["id"],)).fetchone()
        if row != ("ready", metrics["video"]["duration_ms"]):
            raise ValueError(f"The database does not match the benchmark in {folder}")
        rows = db.execute("""
            SELECT kind,start,end,label,confidence,words,hex(vector)
            FROM events WHERE video=?
            ORDER BY kind,start,end,label,confidence,words,vector
        """, (metrics["video"]["id"],))
        for event in rows:
            kind = event[0]
            if kind not in digests:
                digests[kind] = hashlib.sha256()
                counts[kind] = 0
            counts[kind] += 1
            digests[kind].update((json.dumps(event, ensure_ascii=False, separators=(",", ":")) + "\n").encode())
    if counts != metrics["events_by_kind"] or sum(counts.values()) != metrics["video"]["events"]:
        raise ValueError(f"Event counts do not match in {folder}")
    return metrics, {kind: h.hexdigest() for kind, h in digests.items()}


def compare(baseline, candidate):
    a, before = read_result(baseline)
    b, after = read_result(candidate)
    if a.get("source_sha256") and b.get("source_sha256"):
        if a["source_sha256"] != b["source_sha256"]:
            raise ValueError("Source file hashes differ")
    elif a["video"]["id"] != b["video"]["id"]:
        raise ValueError("Source IDs differ without matching source hashes")
    for key in ["duration_ms", "tracks", "interval_ms", "language"]:
        if a["video"].get(key) != b["video"].get(key):
            raise ValueError(f"Indexing settings differ for {key}")
    mismatched = sorted(k for k in before.keys() | after.keys() if before.get(k) != after.get(k))
    return {
        "same_events": not mismatched,
        "different_tracks": mismatched,
        "same_limits": all(a.get(k) == b.get(k) for k in ("memory_max", "cpu_max", "swap_max", "affinity")),
        "elapsed_s": [a["elapsed_s"], b["elapsed_s"]],
        "speedup": a["elapsed_s"] / b["elapsed_s"],
        "time_saved_pct": 100 * (1 - b["elapsed_s"] / a["elapsed_s"]),
        "memory_peak_mib": [a["memory_peak_bytes"] / 2**20, b["memory_peak_bytes"] / 2**20],
        "working_set_peak_mib": [a["max_working_set_bytes"] / 2**20, b["max_working_set_bytes"] / 2**20],
        "avg_cores": [a["avg_cores"], b["avg_cores"]],
        "baseline_sha256_by_kind": before,
        "candidate_sha256_by_kind": after,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    args = parser.parse_args()
    try:
        result = compare(args.baseline, args.candidate)
    except (KeyError, OSError, ValueError, sqlite3.Error) as error:
        parser.error(str(error))
    print(json.dumps(result, indent=2))
    sys.exit(0 if result["same_events"] else 1)
