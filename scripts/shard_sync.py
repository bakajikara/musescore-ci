#!/usr/bin/env python3
"""Transfer sharded .lib outputs and cache deltas between FASTBuild coordinators over TCP 31264."""

from __future__ import annotations

import argparse
import http.client
import http.server
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.parse
from typing import Any


class ReusableThreadingHTTPServer(http.server.ThreadingHTTPServer):
    allow_reuse_address = True


class LimitedReader:
    """Wrap a binary stream so reads stop cleanly at Content-Length bytes."""

    def __init__(self, stream: Any, remaining: int) -> None:
        self._stream = stream
        self._remaining = max(0, int(remaining))

    def read(self, size: int = -1) -> bytes:
        if self._remaining <= 0:
            return b""
        if size is None or size < 0 or size > self._remaining:
            to_read = self._remaining
        else:
            to_read = size
        chunk = self._stream.read(to_read)
        self._remaining -= len(chunk)
        return chunk


def normalize_rel_path(path: str, base_dir: str) -> str:
    """Resolve path relative to base_dir using POSIX separators and reject escapes."""
    cleaned = path.replace("\\", os.sep)
    base_abs = os.path.abspath(base_dir)
    if os.path.isabs(cleaned):
        rel = os.path.relpath(os.path.abspath(cleaned), base_abs)
    else:
        rel = os.path.normpath(cleaned)

    rel_posix = rel.replace("\\", "/")
    if rel_posix in ("", ".") or rel_posix.startswith("../") or rel_posix == ".." or os.path.isabs(rel):
        raise ValueError(f"path escapes base directory: {path}")
    return rel_posix


def safe_target_path(dest_dir: str, rel_posix: str) -> str:
    """Join a tar member relative path onto dest_dir and ensure no path traversal."""
    dest_abs = os.path.abspath(dest_dir)
    parts = [p for p in rel_posix.replace("\\", "/").split("/") if p not in ("", ".")]
    if not parts or any(p == ".." for p in parts):
        raise ValueError(f"unsafe relative tar path: {rel_posix}")
    target = os.path.abspath(os.path.join(dest_abs, *parts))
    if os.path.commonpath([dest_abs, target]) != dest_abs:
        raise ValueError(f"tar path escapes destination: {rel_posix}")
    return target


def extract_tar_stream(
    stream: Any,
    content_length: int,
    dest_map: dict[str, str],
    default_dest: str | None = None,
    skip_existing: bool = False,
) -> tuple[int, int]:
    """Stream-extract regular files from a tar or gzip-compressed tar payload."""
    if content_length <= 0:
        return 0, 0

    limited = LimitedReader(stream, content_length)
    files_extracted = 0
    bytes_extracted = 0

    with tarfile.open(fileobj=limited, mode="r|*") as tf:
        for member in tf:
            if not member.isfile():
                continue
            raw_name = member.name.lstrip("./")
            target_dir = default_dest
            rel_name = raw_name

            if dest_map:
                matched = False
                for prefix, mapped_dir in dest_map.items():
                    pref_slash = prefix.rstrip("/") + "/"
                    if raw_name.startswith(pref_slash):
                        target_dir = mapped_dir
                        rel_name = raw_name[len(pref_slash) :]
                        matched = True
                        break
                if not matched and target_dir is None:
                    continue

            if target_dir is None:
                continue

            dest_path = safe_target_path(target_dir, rel_name)
            src_fh = tf.extractfile(member)
            if src_fh is None:
                continue

            if skip_existing and os.path.exists(dest_path):
                # Drain stream bytes for this member before advancing to the next header.
                while src_fh.read(1024 * 1024):
                    pass
                continue

            os.makedirs(os.path.dirname(dest_path), exist_ok=True)
            tmp_path = f"{dest_path}.part.{threading.get_ident()}"
            written = 0
            try:
                with open(tmp_path, "wb") as out_fh:
                    while True:
                        buf = src_fh.read(1024 * 1024)
                        if not buf:
                            break
                        out_fh.write(buf)
                        written += len(buf)
                os.replace(tmp_path, dest_path)
            except BaseException:
                if os.path.exists(tmp_path):
                    try:
                        os.remove(tmp_path)
                    except OSError:
                        pass
                raise

            files_extracted += 1
            bytes_extracted += written

    # Drain any remaining padding bytes from the HTTP request body.
    while limited.read(65536):
        pass

    return files_extracted, bytes_extracted


def write_marker(path: str, payload: dict[str, Any]) -> None:
    """Atomically write a JSON completion marker file."""
    parent = os.path.dirname(os.path.abspath(path))
    if parent:
        os.makedirs(parent, exist_ok=True)
    tmp_path = f"{path}.tmp.{os.getpid()}"
    with open(tmp_path, "w", encoding="utf-8") as fh:
        json.dump(payload, fh, indent=2)
    os.replace(tmp_path, path)


class SyncState:
    """Thread-safe tracker for expected Secondary library and cache uploads."""

    def __init__(
        self,
        expected_shards: int,
        libs_done_file: str,
        cache_done_file: str,
    ) -> None:
        self._lock = threading.Lock()
        self.expected_shards = max(0, int(expected_shards))
        self.libs_done_file = libs_done_file
        self.cache_done_file = cache_done_file
        self.libs_received: dict[int, dict[str, int]] = {}
        self.cache_received: dict[int, dict[str, int]] = {}

        if self.expected_shards == 0:
            if self.libs_done_file:
                write_marker(self.libs_done_file, {"shards": {}})
            if self.cache_done_file:
                write_marker(self.cache_done_file, {"shards": {}})

    def record_libs(self, shard: int, files: int, total_bytes: int) -> tuple[int, bool]:
        with self._lock:
            self.libs_received[shard] = {"files": files, "bytes": total_bytes}
            count = len(self.libs_received)
            complete = count >= self.expected_shards
            if complete and self.libs_done_file:
                write_marker(self.libs_done_file, {"shards": self.libs_received})
            return count, complete

    def record_cache(self, shard: int, files: int, total_bytes: int) -> tuple[int, bool]:
        with self._lock:
            self.cache_received[shard] = {"files": files, "bytes": total_bytes}
            count = len(self.cache_received)
            complete = count >= self.expected_shards
            if complete and self.cache_done_file:
                write_marker(self.cache_done_file, {"shards": self.cache_received})
            return count, complete


def start_sync_server(
    port: int,
    build_dir: str,
    fbuild_cache_dir: str,
    qmlcache_dir: str,
    state: SyncState,
    autogen_cache_dir: str = "",
) -> ReusableThreadingHTTPServer:
    """Start the Primary HTTP receiver listening on TCP port."""
    shutdown_flag = threading.Event()

    class Handler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def _send_json(self, status: int, payload: dict[str, Any]) -> None:
            body = json.dumps(payload).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self) -> None:
            parsed = urllib.parse.urlparse(self.path)
            if parsed.path == "/health":
                self._send_json(200, {"ok": True})
                return
            self._send_json(404, {"error": "not found"})

        def do_POST(self) -> None:
            parsed = urllib.parse.urlparse(self.path)
            params = urllib.parse.parse_qs(parsed.query)
            content_length = int(self.headers.get("Content-Length") or "0")

            if parsed.path == "/shutdown":
                self._send_json(200, {"ok": True})
                shutdown_flag.set()
                threading.Thread(target=self.server.shutdown, daemon=True).start()
                return

            shard_vals = params.get("shard") or []
            if not shard_vals or not shard_vals[0].isdigit():
                self._send_json(400, {"error": "missing numeric shard query parameter"})
                return
            shard_idx = int(shard_vals[0])

            t0 = time.monotonic()
            try:
                if parsed.path == "/upload-libs":
                    files, total_bytes = extract_tar_stream(
                        stream=self.rfile,
                        content_length=content_length,
                        dest_map={},
                        default_dest=build_dir,
                        skip_existing=False,
                    )
                    count, complete = state.record_libs(shard_idx, files, total_bytes)
                    elapsed = time.monotonic() - t0
                    print(
                        f"Received libs from shard {shard_idx} ({count}/{state.expected_shards}): "
                        f"{files} files, {total_bytes / (1024 * 1024):.1f} MiB in {elapsed:.2f}s",
                        flush=True,
                    )
                    self._send_json(
                        200,
                        {"ok": True, "shard": shard_idx, "files": files, "bytes": total_bytes, "complete": complete},
                    )
                    return

                if parsed.path == "/upload-cache":
                    dest_map: dict[str, str] = {}
                    if fbuild_cache_dir:
                        dest_map["fbuild"] = fbuild_cache_dir
                    if qmlcache_dir:
                        dest_map["qmlcache"] = qmlcache_dir
                    if autogen_cache_dir:
                        dest_map["autogen"] = autogen_cache_dir
                    files, total_bytes = extract_tar_stream(
                        stream=self.rfile,
                        content_length=content_length,
                        dest_map=dest_map,
                        default_dest=None,
                        skip_existing=True,
                    )
                    count, complete = state.record_cache(shard_idx, files, total_bytes)
                    elapsed = time.monotonic() - t0
                    print(
                        f"Received cache delta from shard {shard_idx} ({count}/{state.expected_shards}): "
                        f"{files} files, {total_bytes / (1024 * 1024):.1f} MiB in {elapsed:.2f}s",
                        flush=True,
                    )
                    self._send_json(
                        200,
                        {"ok": True, "shard": shard_idx, "files": files, "bytes": total_bytes, "complete": complete},
                    )
                    return

                self._send_json(404, {"error": "unknown endpoint"})
            except Exception as exc:  # noqa: BLE001
                print(f"Error handling {parsed.path} from shard {shard_idx}: {exc}", file=sys.stderr, flush=True)
                self._send_json(500, {"error": str(exc)})

        def log_message(self, format: str, *args: Any) -> None:
            return

    server = ReusableThreadingHTTPServer(("0.0.0.0", port), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server


def post_tar_file(
    primary_ip: str,
    port: int,
    endpoint: str,
    tar_path: str,
    retry_sec: float = 180.0,
) -> dict[str, Any]:
    """Stream a tar file from disk to Primary via HTTP POST with connection retries."""
    file_size = os.path.getsize(tar_path)
    deadline = time.monotonic() + retry_sec
    last_err: Exception | None = None

    while time.monotonic() < deadline:
        conn: http.client.HTTPConnection | None = None
        try:
            conn = http.client.HTTPConnection(primary_ip, port, timeout=120.0)
            conn.putrequest("POST", endpoint)
            conn.putheader("Content-Type", "application/x-tar")
            conn.putheader("Content-Length", str(file_size))
            conn.putheader("Connection", "close")
            conn.endheaders()

            with open(tar_path, "rb") as fh:
                while True:
                    chunk = fh.read(1024 * 1024)
                    if not chunk:
                        break
                    conn.send(chunk)

            resp = conn.getresponse()
            raw = resp.read().decode("utf-8", errors="replace")
            if resp.status == 200:
                return json.loads(raw)
            raise RuntimeError(f"HTTP {resp.status}: {raw}")
        except (OSError, http.client.HTTPException, ValueError, RuntimeError) as exc:
            last_err = exc
            time.sleep(1.5)
        finally:
            if conn is not None:
                try:
                    conn.close()
                except OSError:
                    pass

    raise RuntimeError(f"Failed to POST {endpoint} to {primary_ip}:{port} within {retry_sec:.0f}s: {last_err}")


def send_libs(
    primary_ip: str,
    port: int,
    shard_idx: int,
    manifest_path: str,
    build_dir: str,
    retry_sec: float = 180.0,
) -> dict[str, Any]:
    """Archive this shard's .lib outputs and upload them to Primary."""
    with open(manifest_path, "r", encoding="utf-8") as fh:
        manifest = json.load(fh)
    libraries = manifest.get("libraries") or []

    t0 = time.monotonic()
    with tempfile.NamedTemporaryFile(prefix=f"shard{shard_idx}-libs-", suffix=".tar.gz", delete=False) as tmp:
        tar_path = tmp.name

    try:
        added = 0
        raw_bytes = 0
        with tarfile.open(tar_path, mode="w:gz", compresslevel=1) as tf:
            for lib_path in libraries:
                rel_posix = normalize_rel_path(str(lib_path), build_dir)
                full_path = os.path.join(build_dir, *rel_posix.split("/"))
                if not os.path.isfile(full_path):
                    raise FileNotFoundError(f"expected shard {shard_idx} library missing: {full_path}")
                raw_bytes += os.path.getsize(full_path)
                tf.add(full_path, arcname=rel_posix, recursive=False)
                added += 1

        tar_mb = os.path.getsize(tar_path) / (1024 * 1024)
        raw_mb = raw_bytes / (1024 * 1024)
        t_pack = time.monotonic() - t0
        resp = post_tar_file(
            primary_ip=primary_ip,
            port=port,
            endpoint=f"/upload-libs?shard={shard_idx}",
            tar_path=tar_path,
            retry_sec=retry_sec,
        )
        t_total = time.monotonic() - t0
        print(
            f"Uploaded shard {shard_idx} libs to {primary_ip}:{port}: "
            f"{added} files ({raw_mb:.1f} MiB -> {tar_mb:.1f} MiB gz, pack {t_pack:.2f}s, total {t_total:.2f}s)",
            flush=True,
        )
        return resp
    finally:
        if os.path.exists(tar_path):
            try:
                os.remove(tar_path)
            except OSError:
                pass


def list_relative_files(root_dir: str) -> set[str]:
    """Return all relative file paths under root_dir using POSIX separators."""
    result: set[str] = set()
    if not root_dir or not os.path.isdir(root_dir):
        return result
    base = os.path.abspath(root_dir)
    for cur, _, filenames in os.walk(base):
        for fname in filenames:
            full = os.path.join(cur, fname)
            rel = os.path.relpath(full, base).replace("\\", "/")
            result.add(rel)
    return result


def snapshot_cache(
    fbuild_cache_dir: str,
    qmlcache_dir: str,
    out_path: str,
    autogen_cache_dir: str = "",
) -> None:
    """Save the set of existing cache files prior to running FBuild."""
    payload = {
        "fbuild": sorted(list_relative_files(fbuild_cache_dir)),
        "qmlcache": sorted(list_relative_files(qmlcache_dir)),
        "autogen": sorted(list_relative_files(autogen_cache_dir)),
    }
    write_marker(out_path, payload)


def send_cache_delta(
    primary_ip: str,
    port: int,
    shard_idx: int,
    snapshot_path: str,
    fbuild_cache_dir: str,
    qmlcache_dir: str,
    retry_sec: float = 60.0,
    autogen_cache_dir: str = "",
) -> dict[str, Any]:
    """Upload only newly created FASTBuild, qmlcachegen, and autogen cache files to Primary."""
    before_fbuild: set[str] = set()
    before_qml: set[str] = set()
    before_autogen: set[str] = set()
    if snapshot_path and os.path.isfile(snapshot_path):
        with open(snapshot_path, "r", encoding="utf-8") as fh:
            snap = json.load(fh)
        before_fbuild = set(snap.get("fbuild") or [])
        before_qml = set(snap.get("qmlcache") or [])
        before_autogen = set(snap.get("autogen") or [])

    new_fbuild = sorted(list_relative_files(fbuild_cache_dir) - before_fbuild)
    new_qml = sorted(list_relative_files(qmlcache_dir) - before_qml)
    new_autogen = sorted(list_relative_files(autogen_cache_dir) - before_autogen)

    t0 = time.monotonic()
    with tempfile.NamedTemporaryFile(prefix=f"shard{shard_idx}-cache-", suffix=".tar", delete=False) as tmp:
        tar_path = tmp.name

    try:
        added = 0
        with tarfile.open(tar_path, mode="w") as tf:
            for rel in new_fbuild:
                full = os.path.join(fbuild_cache_dir, *rel.split("/"))
                if os.path.isfile(full):
                    tf.add(full, arcname=f"fbuild/{rel}", recursive=False)
                    added += 1
            for rel in new_qml:
                full = os.path.join(qmlcache_dir, *rel.split("/"))
                if os.path.isfile(full):
                    tf.add(full, arcname=f"qmlcache/{rel}", recursive=False)
                    added += 1
            for rel in new_autogen:
                full = os.path.join(autogen_cache_dir, *rel.split("/"))
                if os.path.isfile(full):
                    tf.add(full, arcname=f"autogen/{rel}", recursive=False)
                    added += 1

        tar_mb = os.path.getsize(tar_path) / (1024 * 1024)
        resp = post_tar_file(
            primary_ip=primary_ip,
            port=port,
            endpoint=f"/upload-cache?shard={shard_idx}",
            tar_path=tar_path,
            retry_sec=retry_sec,
        )
        elapsed = time.monotonic() - t0
        print(
            f"Uploaded shard {shard_idx} cache delta to {primary_ip}:{port}: "
            f"{added} new files ({tar_mb:.1f} MiB in {elapsed:.2f}s)",
            flush=True,
        )
        return resp
    finally:
        if os.path.exists(tar_path):
            try:
                os.remove(tar_path)
            except OSError:
                pass


def check_failed_secondary_jobs(secondary_job_names: list[str]) -> str | None:
    """Return an error description if any Secondary coordinator GitHub Actions job failed."""
    if not secondary_job_names:
        return None
    repo = os.environ.get("GITHUB_REPOSITORY")
    run_id = os.environ.get("GITHUB_RUN_ID")
    attempt = os.environ.get("GITHUB_RUN_ATTEMPT")
    if not repo or not run_id or not attempt or not shutil.which("gh"):
        return None
    try:
        out = subprocess.check_output(
            [
                "gh",
                "api",
                f"repos/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100",
            ],
            text=True,
            stderr=subprocess.DEVNULL,
        )
        data = json.loads(out)
    except (OSError, subprocess.SubprocessError, ValueError):
        return None

    wanted = set(secondary_job_names)
    for job in data.get("jobs") or []:
        name = str(job.get("name") or "")
        if name not in wanted:
            continue
        if job.get("status") == "completed" and job.get("conclusion") != "success":
            return f"Secondary coordinator job '{name}' ended with conclusion={job.get('conclusion')}"
    return None


def wait_for_marker(
    done_file: str,
    timeout_sec: float,
    secondary_jobs_csv: str = "",
) -> bool:
    """Wait until done_file exists, aborting early if a Secondary job fails."""
    secondary_jobs = [s.strip() for s in secondary_jobs_csv.split(",") if s.strip()]
    start = time.monotonic()
    deadline = start + timeout_sec
    last_api_check = 0.0

    while time.monotonic() < deadline:
        if os.path.isfile(done_file):
            elapsed = time.monotonic() - start
            print(f"Marker ready ({done_file}) after {elapsed:.2f}s", flush=True)
            return True

        now = time.monotonic()
        if secondary_jobs and (now - last_api_check) >= 15.0:
            last_api_check = now
            failure = check_failed_secondary_jobs(secondary_jobs)
            if failure:
                raise RuntimeError(failure)

        time.sleep(0.25)

    return False


def wait_for_server_ready(port: int, timeout_sec: float = 15.0) -> bool:
    """Poll local TCP port until the sync receiver responds to /health."""
    deadline = time.monotonic() + timeout_sec
    while time.monotonic() < deadline:
        conn: http.client.HTTPConnection | None = None
        try:
            conn = http.client.HTTPConnection("127.0.0.1", port, timeout=1.0)
            conn.request("GET", "/health")
            resp = conn.getresponse()
            resp.read()
            if resp.status == 200:
                print(f"Primary shard sync receiver ready on TCP {port}", flush=True)
                return True
        except (OSError, http.client.HTTPException):
            time.sleep(0.25)
        finally:
            if conn is not None:
                try:
                    conn.close()
                except OSError:
                    pass
    return False


def send_shutdown(port: int) -> None:
    """Ask the local Primary sync receiver to shut down cleanly."""
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5.0)
    try:
        conn.request("POST", "/shutdown", body=b"", headers={"Content-Length": "0"})
        conn.getresponse().read()
    except OSError:
        pass
    finally:
        conn.close()


def main() -> int:
    parser = argparse.ArgumentParser(description="Sharded FASTBuild library and cache sync helper")
    parser.add_argument(
        "--mode",
        required=True,
        choices=["receive", "wait-ready", "send-libs", "snapshot-cache", "send-cache", "wait", "shutdown"],
    )
    parser.add_argument("--port", type=int, default=31264)
    parser.add_argument("--primary-ip", default="")
    parser.add_argument("--shard", type=int, default=1)
    parser.add_argument("--expected-shards", type=int, default=0)
    parser.add_argument("--build-dir", default="")
    parser.add_argument("--fbuild-cache-dir", default="")
    parser.add_argument("--qmlcache-dir", default="")
    parser.add_argument("--autogen-cache-dir", default="")
    parser.add_argument("--manifest", default="")
    parser.add_argument("--snapshot", default="")
    parser.add_argument("--libs-done-file", default="")
    parser.add_argument("--cache-done-file", default="")
    parser.add_argument("--done-file", default="")
    parser.add_argument("--secondary-jobs", default="")
    parser.add_argument("--timeout", type=float, default=900.0)
    args = parser.parse_args()

    if args.mode == "receive":
        state = SyncState(
            expected_shards=args.expected_shards,
            libs_done_file=args.libs_done_file,
            cache_done_file=args.cache_done_file,
        )
        server = start_sync_server(
            port=args.port,
            build_dir=args.build_dir,
            fbuild_cache_dir=args.fbuild_cache_dir,
            qmlcache_dir=args.qmlcache_dir,
            state=state,
            autogen_cache_dir=args.autogen_cache_dir,
        )
        print(
            f"Primary shard sync receiver listening on TCP {args.port} "
            f"(expecting {args.expected_shards} secondary shards)",
            flush=True,
        )
        try:
            # Block main thread until /shutdown stops serve_forever.
            while True:
                time.sleep(1.0)
                if server._BaseServer__is_shut_down.is_set():  # type: ignore[attr-defined]
                    break
        except KeyboardInterrupt:
            server.shutdown()
        finally:
            server.server_close()
        return 0

    if args.mode == "wait-ready":
        if not wait_for_server_ready(args.port, timeout_sec=args.timeout):
            print(f"::error::Shard sync receiver not ready on TCP {args.port}", file=sys.stderr)
            return 1
        return 0

    if args.mode == "send-libs":
        send_libs(
            primary_ip=args.primary_ip,
            port=args.port,
            shard_idx=args.shard,
            manifest_path=args.manifest,
            build_dir=args.build_dir,
            retry_sec=args.timeout,
        )
        return 0

    if args.mode == "snapshot-cache":
        snapshot_cache(
            fbuild_cache_dir=args.fbuild_cache_dir,
            qmlcache_dir=args.qmlcache_dir,
            out_path=args.snapshot,
            autogen_cache_dir=args.autogen_cache_dir,
        )
        return 0

    if args.mode == "send-cache":
        send_cache_delta(
            primary_ip=args.primary_ip,
            port=args.port,
            shard_idx=args.shard,
            snapshot_path=args.snapshot,
            fbuild_cache_dir=args.fbuild_cache_dir,
            qmlcache_dir=args.qmlcache_dir,
            retry_sec=args.timeout,
            autogen_cache_dir=args.autogen_cache_dir,
        )
        return 0

    if args.mode == "wait":
        ok = wait_for_marker(
            done_file=args.done_file,
            timeout_sec=args.timeout,
            secondary_jobs_csv=args.secondary_jobs,
        )
        if not ok:
            print(f"::error::Timed out after {args.timeout:.0f}s waiting for {args.done_file}", file=sys.stderr)
            return 1
        return 0

    if args.mode == "shutdown":
        send_shutdown(args.port)
        return 0

    return 2


if __name__ == "__main__":
    raise SystemExit(main())
