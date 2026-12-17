#!/usr/bin/env python3
"""Run Go and Rust benchmark binaries on the target host and record raw JSON."""
import argparse
import json
import os
import platform
import shutil
import subprocess
import sys
import tempfile
from datetime import datetime, timezone

CASES = [
    "sha256",
    "json_parse",
    "ndjson_parse",
    "file_copy",
    "archive_extract",
    "http_check",
    "parallel_hash",
]
REPETITIONS = 3


def run_case(binary, case, tmpdir):
    env = dict(os.environ)
    env["TMPDIR"] = tmpdir
    proc = subprocess.run(
        [binary, case],
        capture_output=True,
        text=True,
        timeout=300,
        env=env,
    )
    if proc.returncode != 0:
        raise RuntimeError(
            f"{binary} {case} failed ({proc.returncode}): {proc.stderr.strip()}"
        )
    lines = [line for line in proc.stdout.splitlines() if line.strip()]
    return json.loads(lines[-1])


def cpu_model():
    try:
        with open("/proc/cpuinfo", encoding="utf-8") as f:
            for line in f:
                if line.startswith("model name"):
                    return line.split(":", 1)[1].strip()
    except OSError:
        pass
    try:
        proc = subprocess.run(
            ["sysctl", "-n", "machdep.cpu.brand_string"],
            capture_output=True, text=True, check=False,
        )
        if proc.returncode == 0 and proc.stdout.strip():
            return proc.stdout.strip()
    except OSError:
        pass
    return platform.processor() or "unknown"


def mem_total_kb():
    try:
        with open("/proc/meminfo", encoding="utf-8") as f:
            for line in f:
                if line.startswith("MemTotal:"):
                    return int(line.split()[1])
    except (OSError, ValueError):
        pass
    try:
        proc = subprocess.run(
            ["sysctl", "-n", "hw.memsize"],
            capture_output=True, text=True, check=False,
        )
        if proc.returncode == 0 and proc.stdout.strip():
            return int(proc.stdout.strip()) // 1024
    except (OSError, ValueError):
        pass
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--go-bin", required=True)
    parser.add_argument("--rust-bin", required=True)
    parser.add_argument("--workdir", required=True)
    parser.add_argument("--out", required=True)
    args = parser.parse_args()

    os.makedirs(args.workdir, exist_ok=True)
    tmpdir = tempfile.mkdtemp(prefix="run-", dir=args.workdir)
    go_bin = os.path.abspath(args.go_bin)
    rust_bin = os.path.abspath(args.rust_bin)
    bins = {"go": go_bin, "rust": rust_bin}
    try:
        for case in CASES:
            for lang in ("go", "rust"):
                run_case(bins[lang], case, tmpdir)

        results = []
        for rep in range(REPETITIONS):
            for case in CASES:
                for lang in ("go", "rust"):
                    entry = run_case(bins[lang], case, tmpdir)
                    entry["language"] = lang
                    entry["rep"] = rep
                    results.append(entry)
            print(f"rep {rep + 1}/{REPETITIONS} done", flush=True)
    finally:
        shutil.rmtree(tmpdir, ignore_errors=True)

    payload = {
        "schema_version": 1,
        "generated_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "host": {
            "hostname": platform.node(),
            "platform": platform.platform(),
            "machine": platform.machine(),
            "cpu_model": cpu_model(),
            "cpu_count": os.cpu_count(),
            "mem_total_kb": mem_total_kb(),
        },
        "binaries": {
            lang: {"path": os.path.basename(path), "bytes": os.path.getsize(path)}
            for lang, path in bins.items()
        },
        "cases": CASES,
        "repetitions": REPETITIONS,
        "results": results,
    }
    with open(args.out, "w", encoding="utf-8") as f:
        json.dump(payload, f, ensure_ascii=False, indent=2)
    print(f"wrote {args.out} ({len(results)} results)")


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:  # noqa: BLE001 - surface a clean remote failure
        print(f"remote runner failed: {exc}", file=sys.stderr)
        sys.exit(1)
