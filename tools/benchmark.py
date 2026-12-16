import argparse
import csv
import datetime
import json
import os
import platform
import sqlite3
import statistics
import subprocess
import time
from pathlib import Path


CGROUP = Path("/sys/fs/cgroup")


def counter(name):
    return int((CGROUP / name).read_text().strip())


def fields(name):
    return {key: int(value) for key, value in (line.split() for line in (CGROUP / name).read_text().splitlines())}


def status(db):
    if not db.exists():
        return "startup", 0
    try:
        with sqlite3.connect(f"{db.as_uri()}?mode=ro", uri=True, timeout=0.1) as connection:
            result = connection.execute("SELECT stage,position FROM videos LIMIT 1").fetchone()
        connection.close()
        if result:
            return result
    except sqlite3.OperationalError:
        pass
    return "startup", 0


def snapshot(start, baseline, db):
    elapsed = time.monotonic() - start
    current = counter("memory.current")
    memory = fields("memory.stat")
    cpu = fields("cpu.stat")
    stage, position = status(db)
    return {
        "elapsed_s": round(elapsed, 4),
        "stage": stage,
        "position_ms": position,
        "cpu_s": round((cpu["usage_usec"] - baseline["usage_usec"]) / 1e6, 6),
        "throttled_s": round((cpu["throttled_usec"] - baseline["throttled_usec"]) / 1e6, 6),
        "working_set_bytes": max(0, current - memory["inactive_file"]),
        "anon_bytes": memory["anon"],
        "file_bytes": memory["file"],
        "current_bytes": current,
        "peak_bytes": counter("memory.peak"),
        "swap_bytes": counter("memory.swap.current"),
    }


def measure(args):
    data = Path(os.getenv("VINDEX_DATA", "data")).resolve()
    data.mkdir(parents=True, exist_ok=True)
    db = data / "index.sqlite"
    if db.exists() or (data / "samples.csv").exists():
        raise ValueError("Use a new data directory for every benchmark")
    if not (CGROUP / "memory.peak").exists():
        raise RuntimeError("This benchmark requires a dedicated Linux container with cgroup v2")
    command = ["vindex", "index"]
    if args.language:
        command.extend(["-language", args.language])
    command.extend(["--", args.file])
    info = {
        "command": command,
        "started_utc": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "architecture": platform.machine(),
        "parallel": os.getenv("VINDEX_PARALLEL") == "1",
        "affinity": sorted(os.sched_getaffinity(0)),
        "cpu_max": (CGROUP / "cpu.max").read_text().strip(),
        "memory_max": (CGROUP / "memory.max").read_text().strip(),
        "swap_max": (CGROUP / "memory.swap.max").read_text().strip(),
        "period_s": args.period,
        "threads": int(os.getenv("VINDEX_THREADS", "3")),
    }
    (data / "environment.json").write_text(json.dumps(info, indent=2) + "\n")
    samples = []
    baseline = fields("cpu.stat")
    with (data / "samples.csv").open("w", newline="") as file, (data / "index.json").open("w") as output:
        start = time.monotonic()
        process = subprocess.Popen(command, stdout=output)
        try:
            while True:
                row = snapshot(start, baseline, db)
                if not samples:
                    writer = csv.DictWriter(file, fieldnames=list(row))
                    writer.writeheader()
                if not samples or samples[-1]["stage"] != row["stage"] or len(samples) % 120 == 0:
                    print(json.dumps(row), flush=True)
                samples.append(row)
                writer.writerow(row)
                file.flush()
                try:
                    result = process.wait(timeout=args.period)
                    elapsed = time.monotonic() - start
                    break
                except subprocess.TimeoutExpired:
                    pass
            last = snapshot(start, baseline, db)
            samples.append(last)
            writer.writerow(last)
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait()
    info.update({
        "exit_code": result,
        "elapsed_s": elapsed,
        "cpu_s": last["cpu_s"],
        "avg_cores": last["cpu_s"] / elapsed,
        "memory_peak_bytes": last["peak_bytes"],
        "oom_events": fields("memory.events"),
        "index_bytes": db.stat().st_size if db.exists() else None,
        "stages": {},
    })
    for key in ["current_bytes", "working_set_bytes", "anon_bytes", "file_bytes", "swap_bytes"]:
        info["max_" + key] = max(s[key] for s in samples)
    info["mean_working_set_bytes"] = round(statistics.mean(s["working_set_bytes"] for s in samples))
    for row in samples:
        stage = info["stages"].setdefault(row["stage"], {
            "first_sample_s": row["elapsed_s"], "last_sample_s": row["elapsed_s"],
            "max_working_set_bytes": 0, "max_anon_bytes": 0,
        })
        stage["last_sample_s"] = row["elapsed_s"]
        for key in ["working_set_bytes", "anon_bytes"]:
            stage["max_" + key] = max(stage["max_" + key], row[key])
    if result == 0:
        video = json.loads((data / "index.json").read_text())
        info["video"] = video
        info["realtime_factor"] = video["duration_ms"] / 1000 / elapsed
        with sqlite3.connect(f"{db.as_uri()}?mode=ro", uri=True) as connection:
            info["events_by_kind"] = dict(connection.execute("SELECT kind, count(*) FROM events GROUP BY kind"))
            info["db_integrity"] = connection.execute("PRAGMA integrity_check").fetchone()[0]
    (data / "benchmark.json").write_text(json.dumps(info, indent=2) + "\n")
    print(json.dumps(info), flush=True)
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("file")
    parser.add_argument("--language", default="")
    parser.add_argument("--period", type=float, default=0.5)
    options = parser.parse_args()
    if not 0.1 <= options.period <= 10:
        parser.error("The sampling period must be between 0.1 and 10 seconds")
    raise SystemExit(measure(options))
