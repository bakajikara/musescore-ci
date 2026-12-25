#!/usr/bin/env python3
"""Unit tests for upstream_cmake_configure.py."""

from __future__ import annotations

import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import upstream_cmake_configure as ucc  # noqa: E402


class UpstreamCmakeConfigureTests(unittest.TestCase):
    def test_is_configure_invocation(self) -> None:
        self.assertTrue(ucc.is_configure_invocation(["..", "-GNinja", "-DCMAKE_BUILD_TYPE=RelWithDebInfo"]))
        self.assertTrue(ucc.is_configure_invocation(["..", "-DCMAKE_BUILD_TYPE=Release"]))
        self.assertFalse(ucc.is_configure_invocation([]))
        self.assertFalse(ucc.is_configure_invocation(["--version"]))
        self.assertFalse(ucc.is_configure_invocation(["--build", "."]))
        self.assertFalse(ucc.is_configure_invocation(["--install", "."]))
        self.assertFalse(ucc.is_configure_invocation(["-P", "script.cmake"]))
        self.assertFalse(ucc.is_configure_invocation(["-E", "copy", "a", "b"]))

    def test_rewrite_cmake_args_inherits_new_upstream_flags_and_strips_cmd_quotes(self) -> None:
        upstream_args = [
            "..",
            "-GNinja",
            "-DCMAKE_BUILD_TYPE=RelWithDebInfo",
            "-DMUSE_MODULE_VST=\"ON\"",
            "-DMUSE_MODULE_DIAGNOSTICS_CRASHREPORT_URL=\"\"\"\"",
            "-DMUSE_NEW_FUTURE_FLAG=ON",
            "-DCMAKE_UNITY_BUILD=ON",
            "-DMUSE_COMPILE_USE_COMPILER_CACHE=ON",
            "-DCMAKE_LINKER=old-link.exe",
        ]
        got = ucc.rewrite_cmake_args(
            upstream_args,
            cache_path="D:/a/.fbuild-cache",
            linker_path="C:/Program Files/LLVM/bin/lld-link.exe",
        )
        self.assertIn("-G", got)
        self.assertEqual(got[got.index("-G") + 1], "FASTBuild")
        self.assertNotIn("-GNinja", got)
        self.assertIn("-DMUSE_MODULE_VST=ON", got)
        self.assertIn("-DMUSE_MODULE_DIAGNOSTICS_CRASHREPORT_URL=", got)
        self.assertIn("-DMUSE_NEW_FUTURE_FLAG=ON", got)
        self.assertIn("-DCMAKE_UNITY_BUILD=OFF", got)
        self.assertNotIn("-DCMAKE_UNITY_BUILD=ON", got)
        self.assertIn("-DMUSE_COMPILE_USE_COMPILER_CACHE=OFF", got)
        self.assertNotIn("-DMUSE_COMPILE_USE_COMPILER_CACHE=ON", got)
        self.assertIn("-DCMAKE_FASTBUILD_CACHE_PATH=D:/a/.fbuild-cache", got)
        self.assertIn("-DCMAKE_FASTBUILD_USE_LIGHTCACHE=OFF", got)
        self.assertIn("-DCMAKE_FASTBUILD_DISABLE_OUTPUT_PRECHECK_EXEC=ON", got)
        self.assertIn("-DCMAKE_LINKER=C:/Program Files/LLVM/bin/lld-link.exe", got)
        self.assertNotIn("-DCMAKE_LINKER=old-link.exe", got)

    def test_rewrite_cmake_args_handles_split_generator_flag(self) -> None:
        got = ucc.rewrite_cmake_args(
            ["..", "-G", "Ninja Multi-Config", "-DMUSE_FOO=1"],
            cache_path="D:/a/.fbuild-cache",
        )
        self.assertEqual(got[:4], ["..", "-G", "FASTBuild", "-DMUSE_FOO=1"])
        self.assertFalse(any(a.startswith("-DCMAKE_LINKER=") for a in got))

    def test_bash_env_shims_cmake_ninja_and_git(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            fake_cmake = os.path.join(tmp, "fake_cmake.py")
            recorded = os.path.join(tmp, "recorded.json")
            marker = os.path.join(tmp, "marker.json")
            bash_env = os.path.join(tmp, "bash_env.sh")

            with open(fake_cmake, "w", encoding="utf-8") as fh:
                fh.write(
                    f"""#!{sys.executable}
import json, sys
if sys.argv[1:] == ["--version"]:
    print("cmake version 4.1.0")
    sys.exit(0)
with open({recorded!r}, "w", encoding="utf-8") as out:
    json.dump(sys.argv[1:], out)
"""
                )
            os.chmod(fake_cmake, os.stat(fake_cmake).st_mode | stat.S_IXUSR)

            ucc._write_bash_env(
                bash_env_path=bash_env,
                script_path=os.path.abspath(ucc.__file__),
                real_cmake=fake_cmake,
                marker_file=marker,
                cache_path="D:/a/.fbuild-cache",
                linker_path="C:/Program Files/LLVM/bin/lld-link.exe",
                revision="abc1234",
                target_ref="feat/demo",
            )

            script = os.path.join(tmp, "mock_ninja_build.sh")
            with open(script, "w", encoding="utf-8") as fh:
                fh.write(
                    """#!/usr/bin/env bash
set -euo pipefail
REV=$(git rev-parse --short=7 HEAD)
BR=$(git rev-parse --abbrev-ref HEAD)
test "$REV" = "abc1234"
test "$BR" = "feat/demo"
cmake --version >/dev/null
ninja --version | grep -q "fastbuild-shim"
cmake .. -GNinja -DMUSE_NEW_UPSTREAM=ON -DMUSE_MODULE_VST='"ON"'
ninja -j 8
ninja install
"""
                )

            env = os.environ.copy()
            env["BASH_ENV"] = bash_env
            res = subprocess.run(["bash", script], env=env, capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, msg=res.stderr + res.stdout)
            self.assertTrue(os.path.isfile(marker))
            with open(recorded, "r", encoding="utf-8") as fh:
                captured = json.load(fh)
            self.assertIn("-G", captured)
            self.assertEqual(captured[captured.index("-G") + 1], "FASTBuild")
            self.assertIn("-DMUSE_NEW_UPSTREAM=ON", captured)
            self.assertIn("-DMUSE_MODULE_VST=ON", captured)
            self.assertIn("-DCMAKE_LINKER=C:/Program Files/LLVM/bin/lld-link.exe", captured)
            self.assertIn("-DCMAKE_EXE_LINKER_FLAGS=/MANIFESTUAC:NO", captured)

    def test_validate_embedded_manifest_rejects_lld_link_ms_asmv1_bug(self) -> None:
        broken_lld_manifest = b"""MZ\x90\x00dummy<assembly xmlns:asmv3="urn:schemas-microsoft-com:asm.v3" xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <ms_asmv1:trustInfo xmlns="urn:schemas-microsoft-com:asm.v3" xmlns:ms_asmv1="urn:schemas-microsoft-com:asm.v1">
    <ms_asmv1:security>
      <ms_asmv1:requestedPrivileges>
        <ms_asmv1:requestedExecutionLevel ms_asmv1:level="asInvoker" ms_asmv1:uiAccess="false"/>
      </ms_asmv1:requestedPrivileges>
    </ms_asmv1:security>
  </ms_asmv1:trustInfo>
</assembly>\x00"""
        with self.assertRaises(ValueError):
            ucc.validate_embedded_manifest_bytes(broken_lld_manifest)

    def test_validate_embedded_manifest_accepts_clean_windows_sxs_manifest(self) -> None:
        valid_manifest = b"""MZ\x90\x00dummy<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0" xmlns:asmv3="urn:schemas-microsoft-com:asm.v3">
  <assemblyIdentity type="win32" name="Muse.MuseScore.MuseScore" version="4.8.0.0" />
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false" />
      </requestedPrivileges>
    </security>
  </trustInfo>
</assembly>\x00"""
        xml_out = ucc.validate_embedded_manifest_bytes(valid_manifest)
        self.assertIn('level="asInvoker"', xml_out)

    def test_find_manifest_exe_pairs_across_subdirectories(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            os.makedirs(os.path.join(tmp, "src", "app"))
            os.makedirs(os.path.join(tmp, "CMakeFiles", "CompilerId"))
            exe_path = os.path.join(tmp, "MuseScore4.exe")
            manifest_path = os.path.join(tmp, "src", "app", "MuseScore4.manifest")
            with open(exe_path, "wb") as fh:
                fh.write(b"MZ")
            with open(manifest_path, "w", encoding="utf-8") as fh:
                fh.write("<assembly/>")
            with open(os.path.join(tmp, "CMakeFiles", "CompilerId", "a.exe"), "wb") as fh:
                fh.write(b"MZ")
            pairs = ucc.find_manifest_exe_pairs(tmp)
            self.assertEqual(pairs, [(exe_path, manifest_path)])


if __name__ == "__main__":
    unittest.main()
