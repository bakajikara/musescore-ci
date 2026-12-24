#!/usr/bin/env python3
"""Unit tests for cmake_skeleton_cache.py."""

from __future__ import annotations

import json
import os
import tempfile
import unittest

import cmake_skeleton_cache


class TestCMakeSkeletonCache(unittest.TestCase):
    def test_hash_invalidation_on_cmake_edit_and_source_file_addition(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            os.makedirs(os.path.join(tmp, "src", "app"))
            os.makedirs(os.path.join(tmp, "build.release"))
            cmake_path = os.path.join(tmp, "CMakeLists.txt")
            cpp_path = os.path.join(tmp, "src", "app", "main.cpp")
            with open(cmake_path, "w", encoding="utf-8") as fh:
                fh.write("project(Demo)\n")
            with open(cpp_path, "w", encoding="utf-8") as fh:
                fh.write("int main() { return 0; }\n")

            h1 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])

            # Editing a .cpp file content must NOT invalidate the CMake configure hash.
            with open(cpp_path, "w", encoding="utf-8") as fh:
                fh.write("int main() { return 42; }\n")
            h2 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertEqual(h1, h2)

            # Adding a new .cpp file MUST invalidate the CMake configure hash.
            with open(os.path.join(tmp, "src", "app", "extra.cpp"), "w", encoding="utf-8") as fh:
                fh.write("void extra() {}\n")
            h3 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertNotEqual(h2, h3)

            # Editing CMakeLists.txt MUST invalidate the CMake configure hash.
            with open(cmake_path, "w", encoding="utf-8") as fh:
                fh.write("project(Demo LANGUAGES CXX)\n")
            h4 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertNotEqual(h3, h4)

    def test_save_and_restore_patches_build_number_revision_and_soundfont(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            build1 = os.path.join(tmp, "build1")
            build2 = os.path.join(tmp, "build2")
            cache_dir = os.path.join(tmp, "cache")
            sf_src = os.path.join(tmp, "sf_src")
            sf_dst = os.path.join(tmp, "sf_dst")
            os.makedirs(build1)
            os.makedirs(sf_src)

            with open(os.path.join(build1, "config.h"), "w", encoding="utf-8") as fh:
                fh.write('#define BN "261224170"\n#define REV "08a6ff7"\n')
            with open(os.path.join(build1, "fbuild.bff"), "w", encoding="utf-8") as fh:
                fh.write("Alias( 'all' ) { .Targets = {} }\n")
            extra_in = os.path.join(tmp, "msvc.txt")
            with open(extra_in, "w", encoding="utf-8") as fh:
                fh.write("c1xx.dll\n")
            with open(os.path.join(sf_src, "MS Basic.sf3"), "wb") as fh:
                fh.write(b"SOUNDFONT_DATA")

            cmake_skeleton_cache.save_skeleton(
                build_dir=build1,
                cache_dir=cache_dir,
                config_hash="abc1234567890def",
                build_number="261224170",
                revision="08a6ff7",
                msvc_extra_path=extra_in,
                soundfont_dir=sf_src,
            )

            extra_out = os.path.join(tmp, "restored_msvc.txt")
            hit = cmake_skeleton_cache.restore_skeleton(
                build_dir=build2,
                cache_dir=cache_dir,
                expected_hash="abc1234567890def",
                new_build_number="261224185",
                new_revision="deadbee",
                msvc_extra_out=extra_out,
                soundfont_dest=sf_dst,
                restore_soundfont=True,
            )
            self.assertTrue(hit)

            with open(os.path.join(build2, "config.h"), "r", encoding="utf-8") as fh:
                cfg = fh.read()
            self.assertIn("261224185", cfg)
            self.assertIn("deadbee", cfg)
            self.assertNotIn("261224170", cfg)

            with open(extra_out, "r", encoding="utf-8") as fh:
                self.assertEqual(fh.read().strip(), "c1xx.dll")
            with open(os.path.join(sf_dst, "MS Basic.sf3"), "rb") as fh:
                self.assertEqual(fh.read(), b"SOUNDFONT_DATA")

            # Mismatched hash must cleanly miss.
            miss = cmake_skeleton_cache.restore_skeleton(
                build_dir=os.path.join(tmp, "build3"),
                cache_dir=cache_dir,
                expected_hash="different_hash00",
                new_build_number="261224185",
                new_revision="deadbee",
            )
            self.assertFalse(miss)

    def test_save_lrelease_pending(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            qm_file = os.path.join(tmp, "de.qm")
            with open(qm_file, "wb") as fh:
                fh.write(b"QM_BINARY")
            pending_path = os.path.join(tmp, "pending.json")
            with open(pending_path, "w", encoding="utf-8") as fh:
                json.dump([{"ts": "de.ts", "qm": qm_file, "key": "k123"}], fh)
            cache_dir = os.path.join(tmp, "lrelease_cache")
            saved = cmake_skeleton_cache.save_lrelease_pending(pending_path, cache_dir)
            self.assertEqual(saved, 1)
            with open(os.path.join(cache_dir, "k123.qm"), "rb") as fh:
                self.assertEqual(fh.read(), b"QM_BINARY")


if __name__ == "__main__":
    unittest.main()
