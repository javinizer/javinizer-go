#!/usr/bin/env python3

import argparse
import collections
import pathlib
import re
import subprocess
import sys

EXCLUDED_RE = re.compile(
    r"(/cmd/(coveragecheck|javinizer-e2e)$)|(/internal/coverage$)|(/(mocks|tui|docs|testutil|web)(/|$))"
)

HEAVY_BUCKETS = (
    frozenset({
        "github.com/javinizer/javinizer-go/internal/database",
        "github.com/javinizer/javinizer-go/internal/api/batch",
        "github.com/javinizer/javinizer-go/internal/api/r18devdump",
        "github.com/javinizer/javinizer-go/cmd/javinizer/commands/actress",
        "github.com/javinizer/javinizer-go/internal/worker",
        "github.com/javinizer/javinizer-go/internal/api/server",
    }),
    frozenset({
        "github.com/javinizer/javinizer-go/internal/workflow",
        "github.com/javinizer/javinizer-go/internal/r18devdump",
        "github.com/javinizer/javinizer-go/cmd/javinizer/commands/token",
        "github.com/javinizer/javinizer-go/cmd/javinizer/commands/history",
        "github.com/javinizer/javinizer-go/internal/scraper/r18dev",
        "github.com/javinizer/javinizer-go/internal/history",
    }),
)


def filter_covered_packages(packages):
    return [pkg for pkg in packages if pkg.strip() and not EXCLUDED_RE.search(pkg)]


def partition_packages(packages, shards):
    if shards < 1:
        raise ValueError("shards must be >= 1")
    cleaned = [pkg.strip() for pkg in packages if pkg.strip()]
    if not cleaned or len(cleaned) != len(set(cleaned)):
        raise ValueError("packages must be non-empty and unique")
    buckets = [[] for _ in range(shards)]
    remaining = []
    for pkg in sorted(cleaned):
        placed = False
        for idx, heavy_set in enumerate(HEAVY_BUCKETS):
            if pkg in heavy_set:
                buckets[idx % shards].append(pkg)
                placed = True
                break
        if not placed:
            remaining.append(pkg)
    for idx, pkg in enumerate(remaining):
        buckets[idx % shards].append(pkg)
    for bucket in buckets:
        bucket.sort()
    flattened = [pkg for bucket in buckets for pkg in bucket]
    if len(flattened) != len(set(flattened)) or collections.Counter(flattened) != collections.Counter(cleaned):
        raise ValueError("partition must be disjoint and exhaustive")
    return buckets


def merge_profiles(input_paths, output_path):
    if not input_paths:
        raise ValueError("at least one coverage profile is required")
    mode = None
    merged = {}
    for raw_path in input_paths:
        path = pathlib.Path(raw_path)
        lines = [line.strip() for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]
        if not lines or not lines[0].startswith("mode: "):
            raise ValueError(f"missing mode header in {path}")
        file_mode = lines[0]
        if mode is None:
            mode = file_mode
        elif file_mode != mode:
            raise ValueError(f"mismatched mode header in {path}: {file_mode} != {mode}")
        for line in lines[1:]:
            parts = line.split()
            if len(parts) != 3:
                raise ValueError(f"malformed coverage line in {path}: {line}")
            block, stmts_raw, count_raw = parts
            stmts = int(stmts_raw)
            count = int(count_raw)
            if stmts < 0 or count < 0:
                raise ValueError(f"negative coverage counter in {path}: {line}")
            prev = merged.get(block)
            if prev is None:
                merged[block] = [stmts, count]
            else:
                if prev[0] != stmts:
                    raise ValueError(f"statement count mismatch for {block}: {prev[0]} != {stmts}")
                prev[1] += count
    out_lines = [mode]
    for block in sorted(merged):
        stmts, count = merged[block]
        out_lines.append(f"{block} {stmts} {count}")
    pathlib.Path(output_path).write_text("\n".join(out_lines) + "\n", encoding="utf-8")


def run_shard(shard, shards, output_path):
    if shard < 1 or shard > shards:
        raise ValueError(f"shard {shard} out of range 1..{shards}")
    listed = subprocess.run(["go", "list", "./..."], capture_output=True, text=True)
    if listed.returncode != 0:
        sys.stderr.write(listed.stderr)
        return listed.returncode
    covered = filter_covered_packages(listed.stdout.splitlines())
    buckets = partition_packages(covered, shards)
    selected = buckets[shard - 1]
    if not selected:
        raise ValueError(f"shard {shard}/{shards} has no packages")
    coverpkg = ",".join(covered)
    cmd = [
        "go",
        "test",
        "-covermode=atomic",
        f"-coverprofile={output_path}",
        f"-coverpkg={coverpkg}",
        "-count=1",
        *selected,
    ]
    print(f"Running coverage shard {shard}/{shards} ({len(selected)}/{len(covered)} packages)", flush=True)
    result = subprocess.run(cmd, capture_output=True, text=True)
    combined = result.stdout + result.stderr
    for line in combined.splitlines():
        if line.startswith(("ok", "github", "--- FAIL", "FAIL", "panic")):
            print(line, flush=True)
    if result.returncode != 0:
        sys.stderr.write("\n--- full test output (coverage shard failed) ---\n")
        sys.stderr.write(combined)
        return result.returncode
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)

    run_p = sub.add_parser("run")
    run_p.add_argument("--shard", type=int, required=True)
    run_p.add_argument("--shards", type=int, default=2)
    run_p.add_argument("--output", required=True)

    merge_p = sub.add_parser("merge")
    merge_p.add_argument("--output", required=True)
    merge_p.add_argument("inputs", nargs="+")

    args = parser.parse_args(argv)
    if args.command == "run":
        return run_shard(args.shard, args.shards, args.output)
    merge_profiles(args.inputs, args.output)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
