#!/usr/bin/env python3
"""Unit tests for fbuild_delta_cache.py."""

from __future__ import annotations

import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import fbuild_delta_cache as fdc  # noqa: E402


def _write_file(root: str, rel: str, data: bytes, mtime: float | None = None) -> str:
    full = os.path.join(root, *rel.split("/"))
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "wb") as fh:
        fh.write(data)
    if mtime is not None:
        os.utime(full, (mtime, mtime))
    return full


class FbuildDeltaCacheTests(unittest.TestCase):
    def test_multi_generation_branch_delta_preserves_prior_commits_and_excludes_base(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            cache_dir = os.path.join(tmp, "cache")
            delta_dir = os.path.join(tmp, "delta")
            snap_file = os.path.join(tmp, "base.json")

            # Generation 1: main has base_a, branch adds feat_1.
            _write_file(cache_dir, "01/base_a", b"base-a", mtime=100.0)
            fdc.snapshot_base(cache_dir, snap_file)
            _write_file(cache_dir, "02/feat_1", b"feat-1", mtime=200.0)

            kept, _, pruned = fdc.extract_delta(cache_dir, snap_file, delta_dir, max_mb=16)
            self.assertEqual(kept, 1)
            self.assertEqual(pruned, 0)
            self.assertEqual(fdc._walk_rel_files(delta_dir), ["02/feat_1"])

            # Generation 2: fresh runner restores main base + previous delta, then adds feat_2.
            cache_dir_2 = os.path.join(tmp, "cache2")
            snap_file_2 = os.path.join(tmp, "base2.json")
            _write_file(cache_dir_2, "01/base_a", b"base-a", mtime=100.0)
            fdc.snapshot_base(cache_dir_2, snap_file_2)
            copied, skipped = fdc.overlay_delta(delta_dir, cache_dir_2)
            self.assertEqual((copied, skipped), (1, 0))
            _write_file(cache_dir_2, "03/feat_2", b"feat-2", mtime=300.0)

            delta_dir_2 = os.path.join(tmp, "delta2")
            kept2, _, pruned2 = fdc.extract_delta(cache_dir_2, snap_file_2, delta_dir_2, max_mb=16)
            self.assertEqual(kept2, 2)
            self.assertEqual(pruned2, 0)
            self.assertEqual(fdc._walk_rel_files(delta_dir_2), ["02/feat_1", "03/feat_2"])

            # Generation 3: after rebase, main now contains feat_1; delta drops feat_1 automatically.
            cache_dir_3 = os.path.join(tmp, "cache3")
            snap_file_3 = os.path.join(tmp, "base3.json")
            _write_file(cache_dir_3, "01/base_a", b"base-a", mtime=100.0)
            _write_file(cache_dir_3, "02/feat_1", b"feat-1", mtime=150.0)
            fdc.snapshot_base(cache_dir_3, snap_file_3)
            copied3, skipped3 = fdc.overlay_delta(delta_dir_2, cache_dir_3)
            self.assertEqual((copied3, skipped3), (1, 1))

            delta_dir_3 = os.path.join(tmp, "delta3")
            kept3, _, _ = fdc.extract_delta(cache_dir_3, snap_file_3, delta_dir_3, max_mb=16)
            self.assertEqual(kept3, 1)
            self.assertEqual(fdc._walk_rel_files(delta_dir_3), ["03/feat_2"])

    def test_extract_delta_prunes_oldest_when_over_max_mb(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            cache_dir = os.path.join(tmp, "cache")
            delta_dir = os.path.join(tmp, "delta")
            snap_file = os.path.join(tmp, "base.json")
            fdc.snapshot_base(cache_dir, snap_file)

            chunk = b"x" * (600 * 1024)
            _write_file(cache_dir, "01/oldest", chunk, mtime=100.0)
            _write_file(cache_dir, "02/newest", chunk, mtime=300.0)

            kept, total_bytes, pruned = fdc.extract_delta(cache_dir, snap_file, delta_dir, max_mb=1)
            self.assertEqual(kept, 1)
            self.assertEqual(pruned, 1)
            self.assertEqual(total_bytes, len(chunk))
            self.assertEqual(fdc._walk_rel_files(delta_dir), ["02/newest"])


if __name__ == "__main__":
    unittest.main()
