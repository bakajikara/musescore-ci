#!/usr/bin/env python3
"""Unit tests for upstream_setup.py."""

from __future__ import annotations

import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import upstream_setup as us  # noqa: E402


SAMPLE_SETUP_BAT = """@echo off
where /q git
IF ERRORLEVEL 1 ( choco install -y git.install )
where /q 7z
IF ERRORLEVEL 1 ( choco install -y 7zip.install )
choco install -y future-sdk
IF %BUILD_WIN_PORTABLE% == ON (
ECHO "=== Installing PortableApps.com Tools ==="
:: portableappslauncher comment mentioning portableappslauncher.zip
CALL "curl.exe" -f -o %TEMP_DIR%\\portableappslauncher.zip "https://cdn.example.org/custom/portableappslauncher.zip"
CALL "7z" x -y %TEMP_DIR%\\portableappslauncher.zip "-oC:\\portableappslauncher"
CALL "curl.exe" -f -o %TEMP_DIR%\\portableappsinstaller.zip "https://s3.amazonaws.com/utils.musescore.org/portableappsinstaller.zip"
CALL "7z" x -y %TEMP_DIR%\\portableappsinstaller.zip "-oC:\\portableappsinstaller"
CALL "curl.exe" -f -o %TEMP_DIR%\\new_portable_tool.zip "https://example.org/new_portable_tool.zip"
)
RMDIR /Q /S "C:\\TEMP"
"""


class UpstreamSetupTests(unittest.TestCase):
    def test_extract_launcher_url(self) -> None:
        self.assertEqual(
            us.extract_launcher_url(SAMPLE_SETUP_BAT),
            "https://cdn.example.org/custom/portableappslauncher.zip",
        )
        self.assertEqual(us.extract_launcher_url("no url here"), us.DEFAULT_LAUNCHER_URL)

    def test_filter_setup_bat_skips_only_portableapps_archives(self) -> None:
        filtered, skipped = us.filter_setup_bat(SAMPLE_SETUP_BAT)
        self.assertEqual(skipped, 4)
        self.assertIn("choco install -y future-sdk", filtered)
        self.assertIn("new_portable_tool.zip", filtered)
        self.assertIn(":: portableappslauncher comment", filtered)
        self.assertNotIn('CALL "curl.exe" -f -o %TEMP_DIR%\\portableappslauncher.zip', filtered)
        self.assertNotIn('CALL "7z" x -y %TEMP_DIR%\\portableappsinstaller.zip', filtered)
        self.assertIn("REM skipped by fast-build", filtered)


if __name__ == "__main__":
    unittest.main()
