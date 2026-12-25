#!/usr/bin/env python3
"""Manage base-vs-branch delta FASTBuild caches for feature branches."""

from __future__ import annotations

import argparse
import json
import os
import shutil
import sys


def _walk_rel_files(root_dir: str) -> list[str]:
    """Return sorted relative POSIX file paths under root_dir."""
    if not os.path.isdir(root_dir):
        return []
    root_abs = os.path.abspath(root_dir)
    result: list[str] = []
    for dirpath, dirnames, filenames in os.walk(root_abs):
        dirnames.sort()
        for fname in sorted(filenames):
            full = os.path.join(dirpath, fname)
            rel = os.path.relpath(full, root_abs).replace("\\", "/")
            result.append(rel)
    return result


def _link_or_copy(src: str, dst: str) -> None:
    """Hardlink src to dst when possible, falling back to copy2."""
    os.makedirs(os.path.dirname(dst), exist_ok=True)
    if os.path.exists(dst):
        os.remove(dst)
    try:
        os.link(src, dst)
    except OSError:
        shutil.copy2(src, dst)


def snapshot_base(cache_dir: str, snapshot_path: str) -> int:
    """Record all files currently in cache_dir as the base cache snapshot."""
    files = _walk_rel_files(cache_dir)
    os.makedirs(os.path.dirname(os.path.abspath(snapshot_path)), exist_ok=True)
    with open(snapshot_path, "w", encoding="utf-8") as fh:
        json.dump(files, fh)
    print(f"Snapshotted {len(files)} base FASTBuild cache files to {snapshot_path}")
    return len(files)


def overlay_delta(delta_dir: str, cache_dir: str) -> tuple[int, int]:
    """Overlay branch delta files into cache_dir without overwriting existing base files."""
    if not os.path.isdir(delta_dir):
        return 0, 0
    os.makedirs(cache_dir, exist_ok=True)
    copied = 0
    skipped = 0
    for rel in _walk_rel_files(delta_dir):
        src = os.path.join(delta_dir, *rel.split("/"))
        dst = os.path.join(cache_dir, *rel.split("/"))
        if os.path.exists(dst):
            skipped += 1
            continue
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        try:
            os.replace(src, dst)
        except OSError:
            shutil.copy2(src, dst)
        copied += 1
    print(f"Overlaid {copied} branch delta files into FASTBuild cache ({skipped} already in base)")
    return copied, skipped


def extract_delta(
    cache_dir: str,
    base_snapshot_path: str,
    delta_dir: str,
    max_mb: int,
) -> tuple[int, int, int]:
    """Extract non-base files from cache_dir into delta_dir with LRU size pruning."""
    base_files: set[str] = set()
    if base_snapshot_path and os.path.isfile(base_snapshot_path):
        with open(base_snapshot_path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
        if isinstance(data, list):
            base_files = set(str(item) for item in data)

    candidates: list[tuple[float, int, str, str]] = []
    for rel in _walk_rel_files(cache_dir):
        if rel in base_files:
            continue
        full = os.path.join(cache_dir, *rel.split("/"))
        try:
            st = os.stat(full)
        except OSError:
            continue
        candidates.append((st.st_mtime, st.st_size, rel, full))

    # Sort newest first so LRU pruning keeps the most recently written/touched objects.
    candidates.sort(key=lambda item: (-item[0], item[2]))
    max_bytes = max(1, max_mb) * 1024 * 1024

    kept: list[tuple[float, int, str, str]] = []
    total_bytes = 0
    pruned = 0
    for item in candidates:
        size = item[1]
        if kept and total_bytes + size > max_bytes:
            pruned += 1
            continue
        kept.append(item)
        total_bytes += size

    if os.path.isdir(delta_dir):
        shutil.rmtree(delta_dir)
    os.makedirs(delta_dir, exist_ok=True)

    for _, _, rel, src in kept:
        dst = os.path.join(delta_dir, *rel.split("/"))
        _link_or_copy(src, dst)

    print(f"DELTA_FILES={len(kept)} DELTA_BYTES={total_bytes} PRUNED={pruned}")
    return len(kept), total_bytes, pruned


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Manage branch delta FASTBuild caches.")
    parser.add_argument("--mode", required=True, choices=["snapshot-base", "overlay", "extract"])
    parser.add_argument("--cache-dir", required=True)
    parser.add_argument("--delta-dir", default="")
    parser.add_argument("--snapshot", default="")
    parser.add_argument("--max-mb", type=int, default=256)
    args = parser.parse_args(argv)

    if args.mode == "snapshot-base":
        if not args.snapshot:
            print("::error::--snapshot is required for snapshot-base", file=sys.stderr)
            return 1
        snapshot_base(args.cache_dir, args.snapshot)
        return 0

    if args.mode == "overlay":
        if not args.delta_dir:
            print("::error::--delta-dir is required for overlay", file=sys.stderr)
            return 1
        overlay_delta(args.delta_dir, args.cache_dir)
        return 0

    if not args.delta_dir:
        print("::error::--delta-dir is required for extract", file=sys.stderr)
        return 1
    extract_delta(args.cache_dir, args.snapshot, args.delta_dir, args.max_mb)
    return 0


if __name__ == "__main__":
    sys.exit(main())
