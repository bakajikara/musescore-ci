#!/usr/bin/env python3
"""Cache and restore pre-build CMake FASTBuild configure skeletons and lrelease .qm files."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import sys
import tarfile
import time
from typing import Any

SKIP_TOP_DIRS = {
    "_ci",
    ".git",
    "build.release",
    "build.install",
    "build.artifacts",
    "dev-docs",
}

CONFIG_SUFFIXES = (
    ".cmake",
    ".in",
    ".qrc",
    ".rc",
    ".manifest",
)

PATH_TRACKED_ROOTS = ("src", "muse", "muse_deps", "share")

PATCHABLE_EXTS = {
    ".bff",
    ".h",
    ".hpp",
    ".c",
    ".cpp",
    ".rc",
    ".ini",
    ".cmake",
    ".txt",
    ".json",
    ".xml",
    ".iss",
    ".in",
    ".manifest",
    ".pc",
    ".bat",
}


def _is_config_file(rel_posix: str, filename: str) -> bool:
    low = filename.lower()
    if low == "cmakelists.txt":
        return True
    for suffix in CONFIG_SUFFIXES:
        if low.endswith(suffix):
            return True
    if low.endswith(".json") and (rel_posix.startswith("buildscripts/") or rel_posix.startswith("share/")):
        return True
    return False


def compute_cmake_config_hash(repo_dir: str, extra_items: list[str] | None = None) -> str:
    """Compute a deterministic hash of all CMake build inputs and tracked source file paths."""
    root = os.path.abspath(repo_dir)
    config_files: list[tuple[str, str]] = []
    tracked_paths: list[str] = []

    for dirpath, dirnames, filenames in os.walk(root):
        rel_dir = os.path.relpath(dirpath, root).replace("\\", "/")
        if rel_dir == ".":
            dirnames[:] = sorted(d for d in dirnames if d not in SKIP_TOP_DIRS)
            top_root = ""
        else:
            dirnames.sort()
            top_root = rel_dir.split("/", 1)[0]

        track_tree = top_root in PATH_TRACKED_ROOTS
        for fname in sorted(filenames):
            rel_posix = fname if rel_dir == "." else f"{rel_dir}/{fname}"
            if track_tree:
                tracked_paths.append(rel_posix)
            if _is_config_file(rel_posix, fname):
                config_files.append((rel_posix, os.path.join(dirpath, fname)))

    h = hashlib.sha256()
    h.update(b"cmake-skeleton-v1\n")
    for item in sorted(extra_items or []):
        h.update(f"extra:{item}\n".encode("utf-8"))

    for rel_posix, full_path in sorted(config_files):
        h.update(f"cfg:{rel_posix}\n".encode("utf-8"))
        with open(full_path, "rb") as fh:
            while True:
                chunk = fh.read(65536)
                if not chunk:
                    break
                h.update(chunk)
        h.update(b"\n")

    h.update(b"---paths---\n")
    for rel_posix in sorted(tracked_paths):
        h.update(f"{rel_posix}\n".encode("utf-8"))

    return h.hexdigest()[:16]


def _safe_extract_tar(tar_path: str, dest_dir: str) -> None:
    os.makedirs(dest_dir, exist_ok=True)
    abs_dest = os.path.abspath(dest_dir)
    with tarfile.open(tar_path, mode="r:*") as tf:
        for member in tf.getmembers():
            norm = os.path.normpath(member.name.replace("\\", "/"))
            if norm in ("", "."):
                continue
            target = os.path.abspath(os.path.join(abs_dest, norm))
            if os.path.commonpath([abs_dest, target]) != abs_dest:
                raise ValueError(f"Unsafe tar member path: {member.name}")
            if member.isdir():
                os.makedirs(target, exist_ok=True)
                continue
            if not member.isfile():
                continue
            os.makedirs(os.path.dirname(target), exist_ok=True)
            src = tf.extractfile(member)
            if src is None:
                continue
            with src, open(target, "wb") as out_fh:
                shutil.copyfileobj(src, out_fh, length=262144)


def _find_patchable_files(build_dir: str, needles: list[bytes]) -> list[str]:
    active_needles = [n for n in needles if n]
    if not active_needles:
        return []
    abs_build = os.path.abspath(build_dir)
    matched: list[str] = []
    for dirpath, dirnames, filenames in os.walk(abs_build):
        dirnames.sort()
        for fname in sorted(filenames):
            _, ext = os.path.splitext(fname)
            if ext.lower() not in PATCHABLE_EXTS:
                continue
            full = os.path.join(dirpath, fname)
            try:
                with open(full, "rb") as fh:
                    data = fh.read()
            except OSError:
                continue
            if any(n in data for n in active_needles):
                rel = os.path.relpath(full, abs_build).replace("\\", "/")
                matched.append(rel)
    return matched


def save_skeleton(
    build_dir: str,
    cache_dir: str,
    config_hash: str,
    build_number: str,
    revision: str,
    msvc_extra_path: str = "",
    soundfont_dir: str = "",
) -> dict[str, Any]:
    """Archive a clean pre-build CMake configure directory into cache_dir."""
    start = time.time()
    os.makedirs(cache_dir, exist_ok=True)
    abs_build = os.path.abspath(build_dir)

    needles = [
        build_number.encode("utf-8") if build_number else b"",
        revision.encode("utf-8") if revision else b"",
    ]
    patched_files = _find_patchable_files(abs_build, needles)

    tar_path = os.path.join(cache_dir, "skeleton.tar")
    tmp_tar = tar_path + ".tmp"
    file_count = 0
    with tarfile.open(tmp_tar, mode="w") as tf:
        for dirpath, dirnames, filenames in os.walk(abs_build):
            dirnames.sort()
            for fname in sorted(filenames):
                full = os.path.join(dirpath, fname)
                rel = os.path.relpath(full, abs_build).replace("\\", "/")
                tf.add(full, arcname=rel, recursive=False)
                file_count += 1
    os.replace(tmp_tar, tar_path)

    has_msvc_extra = False
    if msvc_extra_path and os.path.isfile(msvc_extra_path):
        shutil.copy2(msvc_extra_path, os.path.join(cache_dir, "msvc-extra-files.txt"))
        has_msvc_extra = True

    soundfont_files: list[str] = []
    sf_cache = os.path.join(cache_dir, "soundfont")
    if soundfont_dir and os.path.isdir(soundfont_dir):
        os.makedirs(sf_cache, exist_ok=True)
        for fname in sorted(os.listdir(soundfont_dir)):
            if fname.startswith("MS Basic"):
                src = os.path.join(soundfont_dir, fname)
                if os.path.isfile(src):
                    shutil.copy2(src, os.path.join(sf_cache, fname))
                    soundfont_files.append(fname)

    meta = {
        "hash": config_hash,
        "build_number": build_number,
        "revision": revision,
        "patched_files": patched_files,
        "has_msvc_extra": has_msvc_extra,
        "soundfont_files": soundfont_files,
    }
    with open(os.path.join(cache_dir, "meta.json"), "w", encoding="utf-8") as fh:
        json.dump(meta, fh, indent=2)
    with open(os.path.join(cache_dir, "skeleton.hash"), "w", encoding="utf-8") as fh:
        fh.write(config_hash + "\n")

    size_mb = os.path.getsize(tar_path) / (1024.0 * 1024.0)
    elapsed = time.time() - start
    print(
        f"Saved CMake skeleton ({config_hash}): {file_count} files ({size_mb:.1f} MiB tar, "
        f"{len(patched_files)} patchable, {len(soundfont_files)} soundfont files) in {elapsed:.2f}s",
        flush=True,
    )
    return meta


def restore_skeleton(
    build_dir: str,
    cache_dir: str,
    expected_hash: str,
    new_build_number: str,
    new_revision: str,
    msvc_extra_out: str = "",
    soundfont_dest: str = "",
    restore_soundfont: bool = False,
) -> bool:
    """Restore a cached CMake configure skeleton if the hash matches exactly."""
    start = time.time()
    hash_path = os.path.join(cache_dir, "skeleton.hash")
    tar_path = os.path.join(cache_dir, "skeleton.tar")
    meta_path = os.path.join(cache_dir, "meta.json")
    if not (os.path.isfile(hash_path) and os.path.isfile(tar_path) and os.path.isfile(meta_path)):
        print(f"CMake skeleton cache miss (no cached skeleton for {expected_hash})", flush=True)
        return False

    with open(hash_path, "r", encoding="utf-8") as fh:
        cached_hash = fh.read().strip()
    if cached_hash != expected_hash:
        print(f"CMake skeleton cache miss (cached={cached_hash}, want={expected_hash})", flush=True)
        return False

    with open(meta_path, "r", encoding="utf-8") as fh:
        meta = json.load(fh)

    _safe_extract_tar(tar_path, build_dir)

    old_bn = str(meta.get("build_number") or "")
    old_rev = str(meta.get("revision") or "")
    patched_count = 0
    if (old_bn and new_build_number and old_bn != new_build_number) or (
        old_rev and new_revision and old_rev != new_revision
    ):
        old_bn_b = old_bn.encode("utf-8")
        new_bn_b = new_build_number.encode("utf-8")
        old_rev_b = old_rev.encode("utf-8")
        new_rev_b = new_revision.encode("utf-8")
        for rel in meta.get("patched_files") or []:
            full = os.path.join(build_dir, rel.replace("/", os.sep))
            if not os.path.isfile(full):
                continue
            with open(full, "rb") as fh:
                orig = fh.read()
            updated = orig
            if old_bn and new_build_number and old_bn != new_build_number:
                updated = updated.replace(old_bn_b, new_bn_b)
            if old_rev and new_revision and old_rev != new_revision:
                updated = updated.replace(old_rev_b, new_rev_b)
            if updated != orig:
                with open(full, "wb") as fh:
                    fh.write(updated)
                patched_count += 1

    cached_extra = os.path.join(cache_dir, "msvc-extra-files.txt")
    if msvc_extra_out and os.path.isfile(cached_extra):
        os.makedirs(os.path.dirname(os.path.abspath(msvc_extra_out)), exist_ok=True)
        shutil.copy2(cached_extra, msvc_extra_out)

    sf_restored = 0
    if restore_soundfont and soundfont_dest:
        sf_cache = os.path.join(cache_dir, "soundfont")
        if os.path.isdir(sf_cache):
            os.makedirs(soundfont_dest, exist_ok=True)
            for fname in sorted(os.listdir(sf_cache)):
                src = os.path.join(sf_cache, fname)
                if os.path.isfile(src):
                    shutil.copy2(src, os.path.join(soundfont_dest, fname))
                    sf_restored += 1

    elapsed = time.time() - start
    print(
        f"CMake skeleton cache HIT ({expected_hash}): restored in {elapsed:.2f}s "
        f"(patched {patched_count} files, restored {sf_restored} soundfont files)",
        flush=True,
    )
    return True


def save_lrelease_pending(pending_json: str, cache_dir: str) -> int:
    """Persist cache-missed .qm outputs recorded by fbuild-unity-order into cache_dir."""
    if not pending_json or not os.path.isfile(pending_json):
        return 0
    with open(pending_json, "r", encoding="utf-8") as fh:
        entries = json.load(fh)
    if not entries:
        return 0
    os.makedirs(cache_dir, exist_ok=True)
    saved = 0
    for item in entries:
        qm_path = str(item.get("qm") or "")
        key = str(item.get("key") or "")
        if not qm_path or not key or not os.path.isfile(qm_path):
            continue
        dst = os.path.join(cache_dir, f"{key}.qm")
        tmp = dst + ".tmp"
        shutil.copy2(qm_path, tmp)
        os.replace(tmp, dst)
        saved += 1
    print(f"Saved {saved} lrelease .qm entries into {cache_dir}", flush=True)
    return saved


def main() -> int:
    parser = argparse.ArgumentParser(description="CMake configure skeleton and lrelease cache helper")
    parser.add_argument(
        "--mode",
        required=True,
        choices=["hash", "restore", "save", "save-lrelease"],
    )
    parser.add_argument("--repo-dir", default=".")
    parser.add_argument("--build-dir", default="build.release")
    parser.add_argument("--cache-dir", default="")
    parser.add_argument("--hash", dest="config_hash", default="")
    parser.add_argument("--extra", action="append", default=[])
    parser.add_argument("--build-number", default="")
    parser.add_argument("--revision", default="")
    parser.add_argument("--msvc-extra", default="")
    parser.add_argument("--soundfont-dir", default="")
    parser.add_argument("--restore-soundfont", action="store_true")
    parser.add_argument("--pending-json", default="")
    args = parser.parse_args()

    if args.mode == "hash":
        print(compute_cmake_config_hash(args.repo_dir, args.extra))
        return 0

    if args.mode == "restore":
        ok = restore_skeleton(
            build_dir=args.build_dir,
            cache_dir=args.cache_dir,
            expected_hash=args.config_hash,
            new_build_number=args.build_number,
            new_revision=args.revision,
            msvc_extra_out=args.msvc_extra,
            soundfont_dest=args.soundfont_dir,
            restore_soundfont=args.restore_soundfont,
        )
        return 0 if ok else 1

    if args.mode == "save":
        save_skeleton(
            build_dir=args.build_dir,
            cache_dir=args.cache_dir,
            config_hash=args.config_hash,
            build_number=args.build_number,
            revision=args.revision,
            msvc_extra_path=args.msvc_extra,
            soundfont_dir=args.soundfont_dir,
        )
        return 0

    if args.mode == "save-lrelease":
        saved = save_lrelease_pending(args.pending_json, args.cache_dir)
        print(f"LRELEASE_SAVED={saved}")
        return 0

    return 2


if __name__ == "__main__":
    raise SystemExit(main())
