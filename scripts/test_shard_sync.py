#!/usr/bin/env python3
"""Unit tests for scripts/shard_sync.py."""

from __future__ import annotations

import json
import os
import socket
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import shard_sync  # noqa: E402


def _free_tcp_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


class TestShardSync(unittest.TestCase):
    def test_safe_target_path_rejects_traversal(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            ok = shard_sync.safe_target_path(tmp, "muse/ui/muse_ui.lib")
            self.assertTrue(ok.endswith(os.path.join("muse", "ui", "muse_ui.lib")))
            with self.assertRaises(ValueError):
                shard_sync.safe_target_path(tmp, "../escape.lib")
            with self.assertRaises(ValueError):
                shard_sync.safe_target_path(tmp, "a/../../escape.lib")

    def test_end_to_end_libs_and_cache_delta_transfer(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            primary_build = os.path.join(tmp, "p_build")
            primary_fb = os.path.join(tmp, "p_fbuild")
            primary_qml = os.path.join(tmp, "p_qml")
            os.makedirs(primary_build)
            os.makedirs(primary_fb)
            os.makedirs(primary_qml)

            # Pre-existing cache entry on Primary must not be overwritten.
            existing_primary = os.path.join(primary_fb, "existing.obj")
            with open(existing_primary, "wb") as fh:
                fh.write(b"primary-version")

            sec_build = os.path.join(tmp, "s2_build")
            sec_fb = os.path.join(tmp, "s2_fbuild")
            sec_qml = os.path.join(tmp, "s2_qml")
            os.makedirs(os.path.join(sec_build, "muse", "ui"))
            os.makedirs(sec_fb)
            os.makedirs(sec_qml)

            with open(os.path.join(sec_fb, "existing.obj"), "wb") as fh:
                fh.write(b"secondary-old")
            snap_path = os.path.join(tmp, "snap.json")
            shard_sync.snapshot_cache(sec_fb, sec_qml, snap_path)

            # Simulate new .lib and new cache entries created during FBuild on Shard 2.
            lib_path = os.path.join(sec_build, "muse", "ui", "muse_ui.lib")
            with open(lib_path, "wb") as fh:
                fh.write(b"LIBDATA-1234567890")
            with open(os.path.join(sec_fb, "new_entry.obj"), "wb") as fh:
                fh.write(b"new-fbuild-cache")
            with open(os.path.join(sec_qml, "new.meta.json"), "wb") as fh:
                fh.write(b'{"ok":true}')

            manifest_path = os.path.join(tmp, "manifest.json")
            with open(manifest_path, "w", encoding="utf-8") as fh:
                json.dump({"shard_index": 2, "shard_count": 2, "libraries": [lib_path]}, fh)

            libs_done = os.path.join(tmp, "libs.done")
            cache_done = os.path.join(tmp, "cache.done")
            port = _free_tcp_port()
            state = shard_sync.SyncState(
                expected_shards=1,
                libs_done_file=libs_done,
                cache_done_file=cache_done,
            )
            server = shard_sync.start_sync_server(
                port=port,
                build_dir=primary_build,
                fbuild_cache_dir=primary_fb,
                qmlcache_dir=primary_qml,
                state=state,
            )
            try:
                resp_libs = shard_sync.send_libs(
                    primary_ip="127.0.0.1",
                    port=port,
                    shard_idx=2,
                    manifest_path=manifest_path,
                    build_dir=sec_build,
                    retry_sec=5.0,
                )
                self.assertTrue(resp_libs["ok"])
                self.assertTrue(resp_libs["complete"])
                self.assertTrue(shard_sync.wait_for_marker(libs_done, timeout_sec=5.0))

                got_lib = os.path.join(primary_build, "muse", "ui", "muse_ui.lib")
                with open(got_lib, "rb") as fh:
                    self.assertEqual(fh.read(), b"LIBDATA-1234567890")

                resp_cache = shard_sync.send_cache_delta(
                    primary_ip="127.0.0.1",
                    port=port,
                    shard_idx=2,
                    snapshot_path=snap_path,
                    fbuild_cache_dir=sec_fb,
                    qmlcache_dir=sec_qml,
                    retry_sec=5.0,
                )
                self.assertTrue(resp_cache["ok"])
                self.assertEqual(resp_cache["files"], 2)
                self.assertTrue(shard_sync.wait_for_marker(cache_done, timeout_sec=5.0))

                with open(os.path.join(primary_fb, "new_entry.obj"), "rb") as fh:
                    self.assertEqual(fh.read(), b"new-fbuild-cache")
                with open(os.path.join(primary_qml, "new.meta.json"), "rb") as fh:
                    self.assertEqual(fh.read(), b'{"ok":true}')
                # Existing file on Primary stayed untouched.
                with open(existing_primary, "rb") as fh:
                    self.assertEqual(fh.read(), b"primary-version")
            finally:
                shard_sync.send_shutdown(port)
                server.server_close()


if __name__ == "__main__":
    unittest.main()
