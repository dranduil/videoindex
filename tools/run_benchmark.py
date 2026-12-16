import argparse
import datetime
import hashlib
import json
import os
import subprocess
import sys
from pathlib import Path


def docker(*args):
    return subprocess.check_output(["docker", *args], text=True).strip()


def execute(args):
    media = Path(os.getenv("VINDEX_MEDIA", "media")).resolve(strict=True)
    models = Path(os.getenv("VINDEX_MODELS", "models")).resolve(strict=True)
    relative = Path(args.file)
    source = media / relative
    if relative.is_absolute() or ".." in relative.parts or source.resolve() != source or not source.is_file():
        raise ValueError("Specify a regular file relative to the media directory")
    root = Path(os.getenv("VINDEX_DATA", "data")).resolve() / "benchmarks"
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%S-%fZ")
    dest = root / stamp
    image_id = docker("image", "inspect", args.image, "--format", "{{.Id}}")
    dest.mkdir(parents=True, exist_ok=False)
    command = [
        "create", "--network=none", "--cpus=4", "--memory=8g", "--memory-swap=8g",
        "--init", "--read-only", "--tmpfs", "/tmp:size=512m,mode=1777", "--pids-limit=256",
        "--cap-drop=ALL", "--security-opt=no-new-privileges",
        "-v", "/app/data", "-v", f"{media}:/app/media:ro", "-v", f"{models}:/app/models:ro",
        "-e", f"VINDEX_PARALLEL={int(args.parallel)}", "-e", f"VINDEX_THREADS={args.threads}",
    ]
    if args.cpuset:
        command.append("--cpuset-cpus=" + args.cpuset)
    command.extend(["--entrypoint", "python", image_id, "tools/benchmark.py", "--language", args.language, "--", args.file])
    container = docker(*command)
    print(f"Container {container[:12]} with 4 CPUs, 8 GiB and no swap", flush=True)
    print(f"Saving benchmark results to {dest}", flush=True)
    try:
        subprocess.run(["docker", "start", "-a", container], check=False)
    finally:
        if docker("inspect", "--format", "{{.State.Running}}", container) == "true":
            docker("stop", "-t", "15", container)
        state = json.loads(docker("inspect", "--format", "{{json .State}}", container))
        limits = json.loads(docker("inspect", "--format", "{{json .HostConfig}}", container))
        selected = ("NanoCpus", "CpusetCpus", "Memory", "MemorySwap", "NetworkMode", "ReadonlyRootfs")
        with (dest / "console.log").open("wb") as log:
            subprocess.run(["docker", "logs", container], stdout=log, stderr=subprocess.STDOUT, check=False)
        docker("cp", container + ":/app/data/.", str(dest))
        docker("rm", "--volumes", container)
        with source.open("rb") as stream:
            digest = hashlib.file_digest(stream, "sha256").hexdigest()
        record = {
            "image_id": image_id, "source_sha256": digest, "source_bytes": source.stat().st_size,
            "state": state, "limits": {key: limits.get(key) for key in selected},
        }
        (dest / "run.json").write_text(json.dumps(record, indent=2) + "\n")
    if state["ExitCode"] != 0:
        return state["ExitCode"]
    info = json.loads((dest / "benchmark.json").read_text())
    quota, period = info["cpu_max"].split()
    if quota == "max" or int(quota) != 4 * int(period) or int(info["memory_max"]) != 8 * 2**30 or info["swap_max"] != "0":
        raise RuntimeError("The active cgroup limits do not match the requested 4 CPUs, 8 GiB and zero swap")
    if len(info["affinity"]) < 4:
        print("Warning: fewer than four logical CPUs are available", file=sys.stderr)
    print(f"Index time {info['elapsed_s']:.2f} s")
    print(f"Throughput {info['realtime_factor']:.2f}x real time")
    print(f"Peak cgroup memory {info['memory_peak_bytes'] / 2**20:.1f} MiB")
    print(f"Peak sampled working set {info['max_working_set_bytes'] / 2**20:.1f} MiB")
    print(f"Average CPU cores {info['avg_cores']:.2f}")
    print(f"Index size {info['index_bytes'] / 2**20:.2f} MiB")
    print("Events by type", json.dumps(info["events_by_kind"], sort_keys=True))
    print("Database integrity", info["db_integrity"])
    if state["OOMKilled"] or info["oom_events"]["oom_kill"] or info["max_swap_bytes"]:
        raise RuntimeError("The benchmark detected a memory-limit failure or swap use")
    return 0 if info["db_integrity"] == "ok" and info["video"]["status"] == "ready" else 1


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("file")
    parser.add_argument("--language", default="")
    parser.add_argument("--image", default="vindex:local")
    parser.add_argument("--parallel", action="store_true")
    parser.add_argument("--cpuset", default="")
    parser.add_argument("--threads", type=int, default=3, choices=range(1, 17))
    sys.exit(execute(parser.parse_args()))
