#!/usr/bin/env python3
"""Run upstream setup.bat while skipping cached/unused PortableApps downloads."""

from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
import tempfile


DEFAULT_LAUNCHER_URL = "https://s3.amazonaws.com/utils.musescore.org/portableappslauncher.zip"

LAUNCHER_URL_RE = re.compile(r"https?://[^\s\"']+portableappslauncher\.zip", re.IGNORECASE)
PORTABLEAPPS_ARCHIVE_RE = re.compile(r"portableapps(?:launcher|installer)\.zip", re.IGNORECASE)


def extract_launcher_url(setup_bat_text: str) -> str:
    """Extract the PortableApps.com Launcher download URL from setup.bat, or return default."""
    match = LAUNCHER_URL_RE.search(setup_bat_text)
    if match:
        return match.group(0)
    return DEFAULT_LAUNCHER_URL


def filter_setup_bat(setup_bat_text: str) -> tuple[str, int]:
    """Replace PortableApps archive download/extract commands with harmless comments."""
    out_lines: list[str] = []
    skipped = 0
    for line in setup_bat_text.splitlines():
        stripped = line.lstrip()
        is_comment = stripped.startswith("::") or stripped.upper().startswith("REM ") or stripped.upper() == "REM"
        if not is_comment and PORTABLEAPPS_ARCHIVE_RE.search(line):
            out_lines.append("REM skipped by fast-build (cached or unused PortableApps archive)")
            skipped += 1
        else:
            out_lines.append(line)
    return "\r\n".join(out_lines) + "\r\n", skipped


def cmd_extract_launcher_url(setup_bat_path: str) -> int:
    """Print the extracted PortableApps launcher URL."""
    if os.path.isfile(setup_bat_path):
        with open(setup_bat_path, "r", encoding="utf-8", errors="replace") as fh:
            url = extract_launcher_url(fh.read())
    else:
        url = DEFAULT_LAUNCHER_URL
    print(url)
    return 0


def cmd_run(setup_bat_path: str, repo_dir: str) -> int:
    """Execute filtered upstream setup.bat --portable ON from repo_dir."""
    if not os.path.isfile(setup_bat_path):
        print(f"Upstream setup script not found at {setup_bat_path}; skipping.")
        return 0

    with open(setup_bat_path, "r", encoding="utf-8", errors="replace") as fh:
        raw_text = fh.read()

    filtered_text, skipped = filter_setup_bat(raw_text)
    setup_dir = os.path.dirname(os.path.abspath(setup_bat_path))
    fd, tmp_bat = tempfile.mkstemp(prefix="_fastbuild_setup_", suffix=".bat", dir=setup_dir)
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(filtered_text.encode("utf-8"))
        print(f"Running filtered upstream setup.bat (--portable ON, skipped {skipped} PortableApps lines)...", flush=True)
        res = subprocess.run(
            ["cmd", "/c", tmp_bat, "--portable", "ON"],
            cwd=os.path.abspath(repo_dir),
        )
        return res.returncode
    finally:
        if os.path.exists(tmp_bat):
            try:
                os.remove(tmp_bat)
            except OSError:
                pass


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Inherit upstream Windows setup.bat dependencies.")
    parser.add_argument("--mode", required=True, choices=["extract-launcher-url", "run"])
    parser.add_argument("--setup-bat", default=os.path.join("buildscripts", "ci", "windows", "setup.bat"))
    parser.add_argument("--repo-dir", default=".")
    args = parser.parse_args(argv)

    if args.mode == "extract-launcher-url":
        return cmd_extract_launcher_url(args.setup_bat)
    return cmd_run(args.setup_bat, args.repo_dir)


if __name__ == "__main__":
    sys.exit(main())
