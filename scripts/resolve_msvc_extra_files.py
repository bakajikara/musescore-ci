"""Resolve MSVC compiler runtime DLL dependencies for FASTBuild distribution.

CMake's built-in FASTBuild generator hardcodes a VS 2019-era DLL list for MSVC.
Newer MSVC toolsets (such as VS 18 / MSVC 19.52) add extra runtime DLLs next to
cl.exe/c2.dll. This script computes the transitive closure of local DLL
dependencies using dumpbin and writes one $Root$/<relpath> entry per line for
fbuild-unity-order to inject into Compiler_C and Compiler_CXX (leaving
Compiler_RC untouched).
"""

from __future__ import annotations

import glob
import os
import re
import shutil
import subprocess
import sys

SEED_PATTERNS = (
    "c1*.dll",
    "c2*.dll",
    "mspdb*.dll",
    "msobj*.dll",
    "mspft*.dll",
    "atlprov.dll",
    "mspdbsrv.exe",
    "msvcp140*.dll",
    "vcruntime140*.dll",
    "concrt140.dll",
    "tbb*.dll",
    "1033/clui.dll",
    "1033/mspft140ui.dll",
)

DEPENDENCY_RE = re.compile(r"^\s+([\w.-]+\.dll)\s*$", re.MULTILINE | re.IGNORECASE)


def resolve_extra_files(cl_path: str) -> tuple[str, list[str]]:
    root = os.path.dirname(os.path.abspath(cl_path))
    local_files = {
        entry.lower(): os.path.join(root, entry)
        for entry in os.listdir(root)
        if os.path.isfile(os.path.join(root, entry))
    }

    queue: list[str] = [cl_path]
    for pattern in SEED_PATTERNS:
        queue.extend(glob.glob(os.path.join(root, pattern)))

    seen: dict[str, str] = {}
    while queue:
        current = queue.pop(0)
        if not os.path.isfile(current):
            continue
        rel = os.path.relpath(current, root).replace("\\", "/")
        key = rel.lower()
        if key in seen:
            continue
        seen[key] = rel

        proc = subprocess.run(
            ["dumpbin", "/nologo", "/dependents", current],
            capture_output=True,
            text=True,
            check=False,
        )
        for dep_name in DEPENDENCY_RE.findall(proc.stdout):
            dep_path = local_files.get(dep_name.lower())
            if dep_path:
                queue.append(dep_path)

    extras = sorted(rel for key, rel in seen.items() if key != "cl.exe")
    return root, extras


def main() -> int:
    if len(sys.argv) != 2:
        print(f"usage: {sys.argv[0]} <output-list-file>", file=sys.stderr)
        return 2

    cl_path = shutil.which("cl.exe")
    if not cl_path:
        print("cl.exe not found on PATH", file=sys.stderr)
        return 1

    root, extras = resolve_extra_files(cl_path)
    total_mib = sum(os.path.getsize(os.path.join(root, rel)) for rel in extras) / (1024.0 * 1024.0)
    print(f"Resolved {len(extras)} MSVC ExtraFiles ({total_mib:.1f} MiB): {', '.join(extras)}")

    with open(sys.argv[1], "w", encoding="utf-8") as fh:
        for rel in extras:
            fh.write(f"$Root$/{rel}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
