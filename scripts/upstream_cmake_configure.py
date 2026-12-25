#!/usr/bin/env python3
"""Configure MuseScore with FASTBuild while inheriting upstream build script CMake flags."""

from __future__ import annotations

import argparse
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET


FASTBUILD_OVERRIDE_KEYS = {
    "CMAKE_UNITY_BUILD",
    "MUSE_COMPILE_USE_COMPILER_CACHE",
    "CMAKE_LINKER",
    "CMAKE_FASTBUILD_CACHE_PATH",
    "CMAKE_FASTBUILD_USE_LIGHTCACHE",
    "CMAKE_FASTBUILD_DISABLE_OUTPUT_PRECHECK_EXEC",
}

EMBEDDED_MANIFEST_RE = re.compile(rb"<assembly[\s\S]{0,16384}?</assembly>")


def is_configure_invocation(args: list[str]) -> bool:
    """Return True when cmake args represent a project configure step."""
    if not args:
        return False
    non_configure_flags = {
        "--version",
        "-version",
        "--help",
        "-h",
        "-H",
        "--build",
        "--install",
        "--open",
        "--workflow",
        "-E",
        "-P",
        "--find-package",
        "--system-information",
    }
    for arg in args:
        if arg in non_configure_flags:
            return False
    return True


def _extract_define_key(arg: str) -> str:
    """Return the CMake cache variable name from a -D argument, or empty string."""
    if not arg.startswith("-D"):
        return ""
    body = arg[2:]
    if "=" not in body:
        return ""
    name = body.split("=", 1)[0]
    if ":" in name:
        name = name.split(":", 1)[0]
    return name


def _normalize_define_arg(arg: str) -> str:
    """Strip literal outer double quotes introduced by cmd.exe SET VAR="VAL" assignments."""
    if not arg.startswith("-D") or "=" not in arg:
        return arg
    prefix, val = arg.split("=", 1)
    while len(val) >= 2 and val.startswith('"') and val.endswith('"'):
        val = val[1:-1]
    return f"{prefix}={val}"


def rewrite_cmake_args(
    args: list[str],
    cache_path: str,
    linker_path: str = "",
) -> list[str]:
    """Rewrite upstream Ninja CMake args to FASTBuild and apply FASTBuild overrides."""
    rewritten: list[str] = []
    replaced_generator = False
    existing_exe_linker_flags: list[str] = []
    i = 0
    while i < len(args):
        arg = args[i]
        if arg == "-G" and i + 1 < len(args):
            rewritten.extend(["-G", "FASTBuild"])
            replaced_generator = True
            i += 2
            continue
        if arg.startswith("-G") and len(arg) > 2:
            rewritten.extend(["-G", "FASTBuild"])
            replaced_generator = True
            i += 1
            continue

        key = _extract_define_key(arg)
        if key in FASTBUILD_OVERRIDE_KEYS:
            i += 1
            continue
        if linker_path and key == "CMAKE_EXE_LINKER_FLAGS":
            normalized = _normalize_define_arg(arg)
            val = normalized.split("=", 1)[1].strip()
            if val:
                existing_exe_linker_flags.append(val)
            i += 1
            continue

        rewritten.append(_normalize_define_arg(arg))
        i += 1

    if not replaced_generator:
        rewritten.extend(["-G", "FASTBuild"])

    # Keep CMAKE_UNITY_BUILD=OFF so FASTBuild enables per-target UNITY_BUILD while skipping third-party targets.
    rewritten.extend(
        [
            "-DCMAKE_UNITY_BUILD=OFF",
            "-DMUSE_COMPILE_USE_COMPILER_CACHE=OFF",
            f"-DCMAKE_FASTBUILD_CACHE_PATH={cache_path}",
            "-DCMAKE_FASTBUILD_USE_LIGHTCACHE=OFF",
            "-DCMAKE_FASTBUILD_DISABLE_OUTPUT_PRECHECK_EXEC=ON",
        ]
    )
    if linker_path:
        rewritten.append(f"-DCMAKE_LINKER={linker_path}")
        # Prevent lld-link from synthesizing an asm.v1 trustInfo that corrupts merged manifests (ms_asmv1:level).
        merged_flags = " ".join(existing_exe_linker_flags)
        if "/manifestuac:no" not in merged_flags.lower():
            merged_flags = (merged_flags + " /MANIFESTUAC:NO").strip()
        rewritten.append(f"-DCMAKE_EXE_LINKER_FLAGS={merged_flags}")

    return rewritten


def validate_embedded_manifest_bytes(exe_bytes: bytes) -> str:
    """Validate the embedded Windows SxS manifest in an executable binary and return its XML."""
    matches = EMBEDDED_MANIFEST_RE.findall(exe_bytes)
    if not matches:
        raise ValueError("No embedded <assembly> manifest found in executable")

    # Validate the last embedded manifest block (RT_MANIFEST resource).
    manifest_xml = matches[-1].decode("utf-8", errors="strict")
    if "ms_asmv1:" in manifest_xml:
        raise ValueError("Corrupt lld-link manifest detected (contains invalid 'ms_asmv1:' namespace prefix)")

    try:
        root = ET.fromstring(manifest_xml)
    except ET.ParseError as exc:
        raise ValueError(f"Embedded manifest is not well-formed XML: {exc}") from exc

    exec_levels = [el for el in root.iter() if el.tag.endswith("requestedExecutionLevel")]
    if not exec_levels:
        raise ValueError("Embedded manifest is missing requestedExecutionLevel element")
    for el in exec_levels:
        if "level" not in el.attrib:
            raise ValueError(
                f"requestedExecutionLevel is missing unprefixed 'level' attribute (got {list(el.attrib.keys())})"
            )

    return manifest_xml


def find_manifest_exe_pairs(build_dir: str) -> list[tuple[str, str]]:
    """Find (exe_path, manifest_path) pairs under build_dir matching <stem>.exe to <stem>[.exe].manifest."""
    root_dir = os.path.abspath(build_dir)
    exes_by_stem: dict[str, list[str]] = {}
    manifests_by_stem: dict[str, list[str]] = {}

    for dirpath, dirnames, filenames in os.walk(root_dir):
        dirnames[:] = sorted(d for d in dirnames if d not in ("CMakeFiles", "_CPack_Packages"))
        for fname in sorted(filenames):
            low = fname.lower()
            full = os.path.join(dirpath, fname)
            if low.endswith(".exe"):
                stem = low[:-4]
                exes_by_stem.setdefault(stem, []).append(full)
            elif low.endswith(".exe.manifest"):
                stem = low[: -len(".exe.manifest")]
                manifests_by_stem.setdefault(stem, []).append(full)
            elif low.endswith(".manifest"):
                stem = low[: -len(".manifest")]
                manifests_by_stem.setdefault(stem, []).append(full)

    pairs: list[tuple[str, str]] = []
    for stem in sorted(manifests_by_stem):
        exes = exes_by_stem.get(stem)
        if not exes:
            continue
        manifest_path = manifests_by_stem[stem][0]
        for exe_path in exes:
            pairs.append((exe_path, manifest_path))
    return pairs


def cmd_fix_manifests(build_dir: str) -> int:
    """Re-embed CMake-generated .manifest files via Windows SDK mt.exe and validate them."""
    root_dir = os.path.abspath(build_dir)
    pairs = find_manifest_exe_pairs(root_dir)
    if not pairs:
        print(f"::error::No paired .exe/.manifest files found under {root_dir}", file=sys.stderr)
        return 1

    mt_exe = shutil.which("mt.exe") or shutil.which("mt")
    if not mt_exe:
        print("::error::mt.exe not found on PATH; cannot embed Windows SxS manifest", file=sys.stderr)
        return 1

    for exe_path, manifest_path in pairs:
        print(f"Embedding manifest via mt.exe: {manifest_path} -> {exe_path}", flush=True)
        res = subprocess.run(
            [mt_exe, "-nologo", "-manifest", manifest_path, f"-outputresource:{exe_path};1"],
            capture_output=True,
            text=True,
        )
        if res.returncode != 0:
            print(f"::error::mt.exe failed for {exe_path}:\n{res.stdout}\n{res.stderr}", file=sys.stderr)
            return res.returncode

        with tempfile.NamedTemporaryFile(prefix="sxs-check-", suffix=".xml", delete=False) as tf:
            extracted_xml_path = tf.name
        try:
            ext = subprocess.run(
                [mt_exe, "-nologo", f"-inputresource:{exe_path};#1", f"-out:{extracted_xml_path}"],
                capture_output=True,
                text=True,
            )
            if ext.returncode != 0:
                print(f"::error::mt.exe -inputresource failed for {exe_path}:\n{ext.stdout}\n{ext.stderr}", file=sys.stderr)
                return ext.returncode
            with open(extracted_xml_path, "rb") as fh:
                manifest_bytes = fh.read()
        finally:
            if os.path.exists(extracted_xml_path):
                os.remove(extracted_xml_path)

        try:
            manifest_xml = validate_embedded_manifest_bytes(manifest_bytes)
        except ValueError as exc:
            print(f"::error::Manifest validation failed for {exe_path}: {exc}", file=sys.stderr)
            return 1
        print(f"Verified valid Windows SxS RT_MANIFEST #1 in {exe_path} ({len(manifest_xml)} bytes)", flush=True)

    return 0


def _to_bash_path(path: str) -> str:
    """Convert a native path to a forward-slash path usable by Git Bash."""
    return os.path.abspath(path).replace("\\", "/")


def _write_bash_env(
    bash_env_path: str,
    script_path: str,
    real_cmake: str,
    marker_file: str,
    cache_path: str,
    linker_path: str,
    revision: str,
    target_ref: str,
) -> None:
    """Write a BASH_ENV hook that shims cmake, ninja, and git for upstream build scripts."""
    python_exe = shlex.quote(_to_bash_path(sys.executable))
    script_bash = shlex.quote(_to_bash_path(script_path))
    real_cmake_bash = shlex.quote(_to_bash_path(real_cmake))
    marker_bash = shlex.quote(_to_bash_path(marker_file))
    cache_q = shlex.quote(cache_path)
    linker_q = shlex.quote(linker_path)
    revision_q = shlex.quote(revision)
    ref_q = shlex.quote(target_ref)

    content = f"""cmake() {{
  {python_exe} {script_bash} \\
    --mode shim-cmake \\
    --real-cmake {real_cmake_bash} \\
    --marker-file {marker_bash} \\
    --cache-path {cache_q} \\
    --linker {linker_q} \\
    -- "$@"
}}

ninja() {{
  if [ "${{1:-}}" = "--version" ]; then
    echo "0.0.0-fastbuild-shim"
    return 0
  fi
  echo "Skipping ninja invocation under FASTBuild configure shim: $*"
  return 0
}}

git() {{
  if [ "${{1:-}}" = "rev-parse" ] && [ "${{2:-}}" = "--short=7" ] && [ "${{3:-}}" = "HEAD" ]; then
    printf '%s\\n' {revision_q}
    return 0
  fi
  if [ "${{1:-}}" = "rev-parse" ] && [ "${{2:-}}" = "--abbrev-ref" ] && [ "${{3:-}}" = "HEAD" ]; then
    printf '%s\\n' {ref_q}
    return 0
  fi
  command git "$@"
}}
"""
    with open(bash_env_path, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(content)


def _run_direct_fallback(
    repo_dir: str,
    real_cmake: str,
    build_number: str,
    revision: str,
    cache_path: str,
    linker_path: str,
) -> int:
    """Fallback direct FASTBuild CMake configure when upstream build.bat is unavailable."""
    build_dir = os.path.join(repo_dir, "build.release")
    os.makedirs(build_dir, exist_ok=True)
    cmd = [
        real_cmake,
        "..",
        "-G",
        "FASTBuild",
        "-DCMAKE_BUILD_TYPE=RelWithDebInfo",
        "-DCMAKE_INSTALL_PREFIX=../build.install/App/MuseScore",
        "-DMUSESCORE_BUILD_CONFIGURATION=app-portable",
        "-DMUSE_APP_BUILD_MODE=dev",
        f"-DCMAKE_BUILD_NUMBER={build_number}",
        f"-DMUSESCORE_REVISION={revision}",
        "-DMUE_RUN_LRELEASE=ON",
        "-DMUE_RUN_WINDEPLOYQT=ON",
        "-DMUSE_MODULE_UPDATE=ON",
        "-DMUE_DOWNLOAD_SOUNDFONT=ON",
        "-DMUSE_ENABLE_UNIT_TESTS=OFF",
        "-DMUSE_ENABLE_UNIT_TESTS_CODE_COVERAGE=OFF",
        "-DMUSE_MODULE_DIAGNOSTICS_CRASHPAD_CLIENT=OFF",
        "-DMUSE_MODULE_DIAGNOSTICS_CRASHREPORT_URL=",
        "-DMUSE_MODULE_GLOBAL_LOGGER_DEBUGLEVEL=OFF",
        "-DMUSE_MODULE_VST=ON",
        "-DMUSE_MODULE_NETWORK_WEBSOCKET=ON",
        "-DMUSE_MODULE_AUDIO_PIPEWIRE=OFF",
        "-DCMAKE_SKIP_RPATH=OFF",
        "-DCMAKE_UNITY_BUILD=OFF",
        "-DMUSE_COMPILE_USE_UNITY=ON",
        "-DMUSE_COMPILE_USE_PCH=OFF",
        "-DMUSE_COMPILE_USE_COMPILER_CACHE=OFF",
        "-DCMAKE_MSVC_DEBUG_INFORMATION_FORMAT=",
        f"-DCMAKE_FASTBUILD_CACHE_PATH={cache_path}",
        "-DCMAKE_FASTBUILD_USE_LIGHTCACHE=OFF",
        "-DCMAKE_FASTBUILD_DISABLE_OUTPUT_PRECHECK_EXEC=ON",
    ]
    if linker_path:
        cmd.append(f"-DCMAKE_LINKER={linker_path}")
        cmd.append("-DCMAKE_EXE_LINKER_FLAGS=/MANIFESTUAC:NO")
    print("Upstream build.bat not found; running direct FASTBuild CMake configure fallback.", flush=True)
    res = subprocess.run(cmd, cwd=build_dir)
    return res.returncode


def cmd_shim_cmake(args: argparse.Namespace, forwarded: list[str]) -> int:
    """Intercept cmake calls from upstream scripts, rewriting configure invocations to FASTBuild."""
    if not is_configure_invocation(forwarded):
        res = subprocess.run([args.real_cmake, *forwarded])
        return res.returncode

    rewritten = rewrite_cmake_args(
        forwarded,
        cache_path=args.cache_path,
        linker_path=args.linker,
    )
    print(f"FASTBuild configure (inherited from upstream): {' '.join(rewritten)}", flush=True)
    res = subprocess.run([args.real_cmake, *rewritten])
    if res.returncode == 0 and args.marker_file:
        with open(args.marker_file, "w", encoding="utf-8") as fh:
            json.dump({"args": rewritten, "cwd": os.getcwd()}, fh)
    return res.returncode


def cmd_configure(args: argparse.Namespace) -> int:
    """Run upstream buildscripts/ci/windows/build.bat under a BASH_ENV FASTBuild configure shim."""
    repo_dir = os.path.abspath(args.repo_dir)
    real_cmake = args.real_cmake or shutil.which("cmake")
    if not real_cmake:
        print("::error::cmake executable not found on PATH", file=sys.stderr)
        return 1

    build_bat = os.path.join(repo_dir, "buildscripts", "ci", "windows", "build.bat")
    if not os.path.isfile(build_bat):
        return _run_direct_fallback(
            repo_dir=repo_dir,
            real_cmake=real_cmake,
            build_number=args.build_number,
            revision=args.revision,
            cache_path=args.cache_path,
            linker_path=args.linker,
        )

    with tempfile.TemporaryDirectory(prefix="fb-cmake-shim-") as tmp_dir:
        bash_env_path = os.path.join(tmp_dir, "bash_env.sh")
        marker_file = os.path.join(tmp_dir, "configure-ran.json")
        _write_bash_env(
            bash_env_path=bash_env_path,
            script_path=os.path.abspath(__file__),
            real_cmake=real_cmake,
            marker_file=marker_file,
            cache_path=args.cache_path,
            linker_path=args.linker,
            revision=args.revision,
            target_ref=args.target_ref,
        )

        env = os.environ.copy()
        env["BASH_ENV"] = _to_bash_path(bash_env_path)
        env["CMAKE_GENERATOR"] = "FASTBuild"

        cmd = [
            "cmd",
            "/c",
            "buildscripts\\ci\\windows\\build.bat",
            "--portable",
            "ON",
            "-n",
            args.build_number,
            "--debug_info",
            "OFF",
        ]
        print(f"Running upstream build script under FASTBuild configure shim: {' '.join(cmd)}", flush=True)
        res = subprocess.run(cmd, cwd=repo_dir, env=env)
        if res.returncode != 0:
            print(f"::error::Upstream build.bat exited with code {res.returncode}", file=sys.stderr)
            return res.returncode

        bff_path = os.path.join(repo_dir, "build.release", "fbuild.bff")
        if not os.path.isfile(marker_file) or not os.path.isfile(bff_path):
            print(
                "::error::Upstream build.bat completed without producing build.release/fbuild.bff via FASTBuild shim",
                file=sys.stderr,
            )
            return 1

    return 0


def parse_args(argv: list[str]) -> tuple[argparse.Namespace, list[str]]:
    """Parse CLI arguments, splitting forwarded args after '--' for shim-cmake mode."""
    forwarded: list[str] = []
    if "--" in argv:
        split_idx = argv.index("--")
        own_argv = argv[:split_idx]
        forwarded = argv[split_idx + 1 :]
    else:
        own_argv = argv

    parser = argparse.ArgumentParser(description="Inherit upstream MuseScore CMake flags for FASTBuild.")
    parser.add_argument("--mode", required=True, choices=["configure", "shim-cmake", "fix-manifests"])
    parser.add_argument("--repo-dir", default=".")
    parser.add_argument("--build-dir", default=".")
    parser.add_argument("--real-cmake", default="")
    parser.add_argument("--marker-file", default="")
    parser.add_argument("--build-number", default="")
    parser.add_argument("--revision", default="")
    parser.add_argument("--target-ref", default="main")
    parser.add_argument("--cache-path", default="D:/a/.fbuild-cache")
    parser.add_argument("--linker", default="")
    return parser.parse_args(own_argv), forwarded


def main(argv: list[str] | None = None) -> int:
    args, forwarded = parse_args(sys.argv[1:] if argv is None else argv)
    if args.mode == "shim-cmake":
        return cmd_shim_cmake(args, forwarded)
    if args.mode == "fix-manifests":
        return cmd_fix_manifests(args.build_dir)
    return cmd_configure(args)


if __name__ == "__main__":
    sys.exit(main())
