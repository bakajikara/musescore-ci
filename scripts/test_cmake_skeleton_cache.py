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

            # Generated run_lupdate placeholder .ts files MUST NOT change the hash so Primary and Secondaries match.
            os.makedirs(os.path.join(tmp, "share", "locale"), exist_ok=True)
            with open(os.path.join(tmp, "share", "locale", "musescore_en@placeholder.ts"), "w", encoding="utf-8") as fh:
                fh.write("<TS/>\n")
            h5 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertEqual(h4, h5)

            # Editing upstream buildscripts/ci/windows/build.bat or ninja_build.sh MUST invalidate the hash.
            os.makedirs(os.path.join(tmp, "buildscripts", "ci", "windows"), exist_ok=True)
            with open(os.path.join(tmp, "ninja_build.sh"), "w", encoding="utf-8") as fh:
                fh.write("echo v1\n")
            h6 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertNotEqual(h5, h6)
            with open(os.path.join(tmp, "buildscripts", "ci", "windows", "build.bat"), "w", encoding="utf-8") as fh:
                fh.write("SET FOO=1\n")
            h7 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertNotEqual(h6, h7)
            with open(os.path.join(tmp, "buildscripts", "ci", "windows", "setup.bat"), "w", encoding="utf-8") as fh:
                fh.write("choco install -y demo\n")
            h8 = cmake_skeleton_cache.compute_cmake_config_hash(tmp, ["qt=6.11.2"])
            self.assertNotEqual(h7, h8)

    def test_save_and_restore_patches_build_number_revision_and_install_extras(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            build1 = os.path.join(tmp, "build1")
            build2 = os.path.join(tmp, "build2")
            install1 = os.path.join(tmp, "install1")
            install2 = os.path.join(tmp, "install2")
            cache_dir = os.path.join(tmp, "cache")
            sf_src = os.path.join(tmp, "sf_src")
            sf_dst = os.path.join(tmp, "sf_dst")
            os.makedirs(build1)
            os.makedirs(os.path.join(install1, "App", "AppInfo"))
            os.makedirs(sf_src)

            with open(os.path.join(build1, "config.h"), "w", encoding="utf-8") as fh:
                fh.write('#define BN "261224170"\n#define REV "08a6ff7"\n')
            with open(os.path.join(build1, "fbuild.bff"), "w", encoding="utf-8") as fh:
                fh.write("Alias( 'all' ) { .Targets = {} }\n")
            with open(os.path.join(install1, "App", "AppInfo", "appinfo.ini"), "w", encoding="utf-8") as fh:
                fh.write("DisplayVersion=4.7.0.261224170 (08a6ff7)\n")
            extra_in = os.path.join(tmp, "msvc.txt")
            with open(extra_in, "w", encoding="utf-8") as fh:
                fh.write("c1xx.dll\n")
            with open(os.path.join(sf_src, "SF_VERSION"), "w", encoding="utf-8") as fh:
                fh.write("0.4\n")
            with open(os.path.join(sf_src, "MS Basic.sf3"), "wb") as fh:
                fh.write(b"SOUNDFONT_DATA")

            # Unchanged SF_VERSION skips copying the large SoundFont into cache_dir.
            meta = cmake_skeleton_cache.save_skeleton(
                build_dir=build1,
                cache_dir=cache_dir,
                config_hash="abc1234567890def",
                build_number="261224170",
                revision="08a6ff7",
                msvc_extra_path=extra_in,
                soundfont_dir=sf_src,
                sf_version_before="0.4",
                install_dir=install1,
            )
            self.assertEqual(meta["soundfont_files"], [])
            self.assertEqual(meta["install_files"], ["App/AppInfo/appinfo.ini"])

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
                install_dest=install2,
                restore_install=True,
            )
            self.assertTrue(hit)

            with open(os.path.join(build2, "config.h"), "r", encoding="utf-8") as fh:
                cfg = fh.read()
            self.assertIn("261224185", cfg)
            self.assertIn("deadbee", cfg)
            self.assertNotIn("261224170", cfg)

            with open(os.path.join(install2, "App", "AppInfo", "appinfo.ini"), "r", encoding="utf-8") as fh:
                appinfo = fh.read()
            self.assertEqual(appinfo.strip(), "DisplayVersion=4.7.0.261224185 (deadbee)")

            with open(extra_out, "r", encoding="utf-8") as fh:
                self.assertEqual(fh.read().strip(), "c1xx.dll")

            # Pre-extracted hit reuses existing build2; mismatched pre-extracted wipes stale dir.
            stale_dir = os.path.join(tmp, "stale_pre")
            os.makedirs(stale_dir)
            with open(os.path.join(stale_dir, "fbuild.bff"), "w", encoding="utf-8") as fh:
                fh.write("stale\n")
            miss = cmake_skeleton_cache.restore_skeleton(
                build_dir=stale_dir,
                cache_dir=cache_dir,
                expected_hash="different_hash00",
                new_build_number="261224185",
                new_revision="deadbee",
                pre_extracted=True,
            )
            self.assertFalse(miss)
            self.assertFalse(os.path.exists(stale_dir))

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

    def test_save_vcvars_bat_records_incremental_path_and_new_vars(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            before_file = os.path.join(tmp, "before.json")
            out_bat = os.path.join(tmp, "vcvars-env.bat")
            orig_path = os.environ.get("PATH", "")
            cmake_skeleton_cache.dump_env(before_file)
            os.environ["PATH"] = "/msvc/bin;" + orig_path
            os.environ["TEST_VC_INCLUDE"] = "C:\\VC\\Include"
            try:
                changed = cmake_skeleton_cache.save_vcvars_bat(
                    before_env_file=before_file,
                    out_bat=out_bat,
                    vs_dir="C:\\VS\\18",
                    linker_path="C:/LLVM/lld-link.exe",
                    cmake_ver="4.5.0",
                )
            finally:
                os.environ["PATH"] = orig_path
                os.environ.pop("TEST_VC_INCLUDE", None)

            self.assertGreaterEqual(changed, 2)
            with open(out_bat, "r", encoding="utf-8") as fh:
                content = fh.read()
            self.assertIn('SET "PATH=/msvc/bin;%PATH%"', content)
            self.assertIn('SET "TEST_VC_INCLUDE=C:\\VC\\Include"', content)
            self.assertIn('SET "LLD_LINK_PATH=C:/LLVM/lld-link.exe"', content)


if __name__ == "__main__":
    unittest.main()
