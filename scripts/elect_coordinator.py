#!/usr/bin/env python3
"""Elect the fastest Tailscale peer as FASTBuild Coordinator across symmetric CI nodes."""

from __future__ import annotations

import ast
import concurrent.futures
import glob
import http.server
import json
import os
import platform
import shutil
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
from typing import Any


def detect_cpu_model() -> str:
    """Return a human-readable CPU model string on Windows or Linux."""
    if os.name == "nt":
        try:
            import winreg  # type: ignore[import-not-found]

            key_path = r"HARDWARE\DESCRIPTION\System\CentralProcessor\0"
            with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, key_path) as key:
                value, _ = winreg.QueryValueEx(key, "ProcessorNameString")
                if isinstance(value, str) and value.strip():
                    return value.strip()
        except OSError:
            pass
    proc = platform.processor().strip()
    if proc:
        return proc
    return platform.machine() or "unknown"


def _load_benchmark_corpus() -> list[tuple[str, bytes]]:
    """Load a deterministic set of stdlib Python files into memory before timing."""
    stdlib_dir = os.path.dirname(os.__file__)
    candidates = [
        "ast.py",
        "inspect.py",
        "argparse.py",
        "difflib.py",
        "tarfile.py",
        "zipfile.py",
        "decimal.py",
        "typing.py",
    ]
    corpus: list[tuple[str, bytes]] = []
    for rel in candidates:
        full_path = os.path.join(stdlib_dir, rel)
        if not os.path.isfile(full_path):
            continue
        try:
            with open(full_path, "rb") as fh:
                raw = fh.read()
            text = raw.decode("utf-8", errors="ignore")
            corpus.append((text, raw))
        except OSError:
            continue

    if not corpus:
        for path in sorted(glob.glob(os.path.join(stdlib_dir, "*.py")))[:8]:
            try:
                with open(path, "rb") as fh:
                    raw = fh.read()
                corpus.append((raw.decode("utf-8", errors="ignore"), raw))
            except OSError:
                continue

    return corpus


def _bench_worker(duration_sec: float, corpus_bytes: list[bytes]) -> float:
    """Run GIL-releasing zlib compression workload for duration_sec and return MB processed."""
    if not corpus_bytes:
        return 0.0

    total_bytes = 0
    idx = 0
    count = len(corpus_bytes)
    deadline = time.perf_counter() + duration_sec
    while time.perf_counter() < deadline:
        raw = corpus_bytes[idx % count]
        zlib.compress(raw, level=1)
        total_bytes += len(raw)
        idx += 1

    return total_bytes / (1024.0 * 1024.0)


def run_cpu_benchmark(duration_sec: float = 0.25, workers: int | None = None) -> float:
    """Measure aggregate multi-core compression throughput in MB/s without process spawn overhead."""
    corpus = _load_benchmark_corpus()
    corpus_bytes = [raw for _, raw in corpus if raw]
    if not corpus_bytes:
        return 0.0

    worker_count = workers if workers is not None else max(1, os.cpu_count() or 1)
    start = time.perf_counter()
    if worker_count == 1:
        total_mb = _bench_worker(duration_sec, corpus_bytes)
    else:
        with concurrent.futures.ThreadPoolExecutor(max_workers=worker_count) as pool:
            futures = [pool.submit(_bench_worker, duration_sec, corpus_bytes) for _ in range(worker_count)]
            total_mb = sum(fut.result() for fut in futures)
    elapsed = max(0.001, time.perf_counter() - start)
    return round(total_mb / elapsed, 2)


def select_leader(entries: list[dict[str, Any]]) -> dict[str, Any]:
    """Select the single highest-scoring node, breaking ties by lowest node index."""
    if not entries:
        raise ValueError("cannot select leader from empty candidate list")
    return max(entries, key=lambda item: (float(item["score"]), -int(item["node"])))


def assign_cluster_roles(
    entries: list[dict[str, Any]],
    coordinator_count: int = 1,
    strategy: str = "fastest",
    total_nodes: int = 0,
) -> dict[str, Any]:
    """Assign K coordinators and disjoint speed-balanced worker pools."""
    if not entries:
        raise ValueError("cannot assign roles from empty candidate list")

    ranked = sorted(entries, key=lambda item: (-float(item["score"]), int(item["node"])))
    k = max(1, min(int(coordinator_count), len(ranked)))

    normalized_strategy = (strategy or "fastest").strip().lower()
    if normalized_strategy == "mid" and len(ranked) >= 2 * k:
        coordinators = ranked[k : 2 * k]
        workers = ranked[:k] + ranked[2 * k :]
    else:
        normalized_strategy = "fastest"
        coordinators = ranked[:k]
        workers = ranked[k:]

    # Sort workers fastest-first and distribute them proportionally to coordinator speed.
    workers_sorted = sorted(workers, key=lambda item: (-float(item["score"]), int(item["node"])))
    coord_caps = [max(0.01, float(item["score"])) for item in coordinators]
    shard_worker_nodes: list[list[int]] = [[] for _ in range(k)]
    shard_worker_sums: list[float] = [0.0 for _ in range(k)]
    worker_to_shard: dict[str, int] = {}

    for worker in workers_sorted:
        w_score = max(0.01, float(worker["score"]))
        best_idx = 0
        best_ratio = (shard_worker_sums[0] + w_score) / coord_caps[0]
        for idx in range(1, k):
            ratio = (shard_worker_sums[idx] + w_score) / coord_caps[idx]
            if ratio < best_ratio:
                best_ratio = ratio
                best_idx = idx
        shard_worker_nodes[best_idx].append(int(worker["node"]))
        shard_worker_sums[best_idx] += float(worker["score"])
        worker_to_shard[str(int(worker["node"]))] = best_idx + 1

    # Assign any not-yet-reported nodes (late joiners after fast quorum) as workers.
    reported_nodes = {int(item["node"]) for item in entries}
    if total_nodes > len(reported_nodes):
        median_score = float(ranked[len(ranked) // 2]["score"])
        for late_node in range(1, total_nodes + 1):
            if late_node in reported_nodes:
                continue
            best_idx = 0
            best_ratio = (shard_worker_sums[0] + median_score) / coord_caps[0]
            for idx in range(1, k):
                ratio = (shard_worker_sums[idx] + median_score) / coord_caps[idx]
                if ratio < best_ratio:
                    best_ratio = ratio
                    best_idx = idx
            shard_worker_nodes[best_idx].append(late_node)
            shard_worker_sums[best_idx] += median_score
            worker_to_shard[str(late_node)] = best_idx + 1

    shard_entries: list[dict[str, Any]] = []
    for idx, coord in enumerate(coordinators):
        shard_entries.append(
            {
                "shard_index": idx + 1,
                "node": int(coord["node"]),
                "ip": str(coord["ip"]),
                "score": float(coord["score"]),
                "cpu": str(coord["cpu"]),
                "worker_nodes": shard_worker_nodes[idx],
                "worker_speed_sum": round(shard_worker_sums[idx], 2),
            }
        )

    return {
        "strategy": normalized_strategy,
        "coordinator_count": k,
        "coordinators": shard_entries,
        "worker_to_shard": worker_to_shard,
    }


def format_node_job_name(node_idx: int, total_nodes: int) -> str:
    """Format matrix job display name with zero-padding matching the workflow matrix."""
    width = len(str(total_nodes))
    return f"node ({node_idx:0{width}d}/{total_nodes})"


def format_node_hostname(prefix: str, node_idx: int, total_nodes: int) -> str:
    """Format Tailscale hostname with zero-padding matching the workflow matrix."""
    width = len(str(total_nodes))
    return f"{prefix}{node_idx:0{width}d}".lower()


def parse_node_index(hostname: str, prefix: str) -> int | None:
    """Extract positive integer node index from a Tailscale hostname matching prefix."""
    low_host = hostname.lower()
    low_prefix = prefix.lower()
    if not low_host.startswith(low_prefix):
        return None
    suffix = low_host[len(low_prefix):]
    if not suffix.isdigit():
        return None
    val = int(suffix)
    if val <= 0:
        return None
    return val


def get_tailscale_exe() -> str:
    """Locate the Tailscale CLI binary."""
    found = shutil.which("tailscale")
    if found:
        return found
    return r"C:\Program Files\Tailscale\tailscale.exe"


def get_tailscale_peers(prefix: str) -> tuple[str, dict[int, str]]:
    """Return (self_ipv4, {node_index: ipv4}) for online Tailscale peers matching prefix."""
    ts_exe = get_tailscale_exe()
    out = subprocess.check_output([ts_exe, "status", "--json"], text=True)
    data = json.loads(out)

    self_info = data.get("Self") or {}
    self_ip = next((ip for ip in (self_info.get("TailscaleIPs") or []) if "." in ip), "")

    peers: dict[int, str] = {}
    for peer in (data.get("Peer") or {}).values():
        if not peer.get("Online"):
            continue
        host = peer.get("HostName") or ""
        node_idx = parse_node_index(host, prefix)
        if node_idx is None:
            continue
        ipv4 = next((ip for ip in (peer.get("TailscaleIPs") or []) if "." in ip), "")
        if ipv4:
            peers[node_idx] = ipv4

    return self_ip, peers


def http_get_json(ip: str, port: int, path: str, timeout: float = 2.0) -> dict[str, Any] | None:
    """Fetch a JSON response from a peer's election endpoint."""
    url = f"http://{ip}:{port}{path}"
    req = urllib.request.Request(url, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            if resp.status != 200:
                return None
            return json.loads(resp.read().decode("utf-8"))
    except (OSError, urllib.error.URLError, ValueError):
        return None


def http_post_json(ip: str, port: int, path: str, payload: dict[str, Any], timeout: float = 2.0) -> bool:
    """Push a JSON payload to a peer's election endpoint."""
    url = f"http://{ip}:{port}{path}"
    body = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(
        url,
        data=body,
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status == 200
    except (OSError, urllib.error.URLError, ValueError):
        return False


class ElectionState:
    """Thread-safe container shared with the local HTTP server."""

    def __init__(self, self_entry: dict[str, Any]) -> None:
        self._lock = threading.Lock()
        self.self_entry = self_entry
        self.decision: dict[str, Any] | None = None
        self.acked_nodes: set[int] = set()
        self.decision_event = threading.Event()

    def set_decision(self, decision: dict[str, Any]) -> None:
        with self._lock:
            self.decision = decision
            self.decision_event.set()

    def mark_acked(self, node_idx: int) -> None:
        with self._lock:
            self.acked_nodes.add(node_idx)

    def get_decision(self, requester: int | None = None) -> dict[str, Any]:
        with self._lock:
            if self.decision is None:
                return {"status": "pending"}
            if requester is not None:
                self.acked_nodes.add(requester)
            return dict(self.decision)

    def acked_count(self) -> int:
        with self._lock:
            return len(self.acked_nodes)


class ReusableThreadingHTTPServer(http.server.ThreadingHTTPServer):
    allow_reuse_address = True


def start_election_server(port: int, state: ElectionState) -> http.server.ThreadingHTTPServer:
    """Start a threaded HTTP server exposing /score and /decision."""

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            parsed = urllib.parse.urlparse(self.path)
            if parsed.path == "/score":
                payload = state.self_entry
            elif parsed.path == "/decision":
                params = urllib.parse.parse_qs(parsed.query)
                req_vals = params.get("from") or []
                requester: int | None = None
                if req_vals and req_vals[0].isdigit():
                    requester = int(req_vals[0])
                payload = state.get_decision(requester)
            else:
                self.send_response(404)
                self.end_headers()
                return

            body = json.dumps(payload).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self) -> None:
            parsed = urllib.parse.urlparse(self.path)
            if parsed.path != "/decision":
                self.send_response(404)
                self.end_headers()
                return
            length = int(self.headers.get("Content-Length") or "0")
            raw = self.rfile.read(length) if length > 0 else b""
            try:
                payload = json.loads(raw.decode("utf-8"))
            except (UnicodeDecodeError, ValueError):
                self.send_response(400)
                self.end_headers()
                return
            if not isinstance(payload, dict) or payload.get("status") != "decided":
                self.send_response(400)
                self.end_headers()
                return
            state.set_decision(payload)
            body = b'{"ok":true}'
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, format: str, *args: Any) -> None:
            # Silence per-request stderr noise.
            return

    server = ReusableThreadingHTTPServer(("0.0.0.0", port), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server


def run_referee_election(
    self_entry: dict[str, Any],
    total_nodes: int,
    prefix: str,
    port: int,
    state: ElectionState,
    coordinator_count: int = 1,
    strategy: str = "fastest",
    collect_window_sec: float = 1.5,
    max_wait_sec: float = 20.0,
    ack_wait_sec: float = 10.0,
) -> dict[str, Any]:
    """Collect benchmark scores from peers, assign coordinators/workers, and push the decision."""
    scores: dict[int, dict[str, Any]] = {int(self_entry["node"]): self_entry}
    start = time.time()
    first_peer_time: float | None = None
    quorum = min(total_nodes, max(coordinator_count + 4, (total_nodes * 3) // 4))

    while True:
        now = time.time()
        if len(scores) >= total_nodes:
            break
        if now - start >= max_wait_sec:
            break
        if first_peer_time is not None:
            since_first = now - first_peer_time
            if len(scores) >= quorum and since_first >= 1.0:
                break
            if since_first >= 5.0 and len(scores) >= coordinator_count:
                break

        _, peers = get_tailscale_peers(prefix)
        pending = [(node_idx, ip) for node_idx, ip in sorted(peers.items()) if node_idx not in scores]
        if pending:
            with concurrent.futures.ThreadPoolExecutor(max_workers=min(20, len(pending))) as pool:
                future_map = {
                    pool.submit(http_get_json, ip, port, "/score", 0.6): (node_idx, ip)
                    for node_idx, ip in pending
                }
                for fut in concurrent.futures.as_completed(future_map):
                    node_idx, ip = future_map[fut]
                    resp = fut.result()
                    if resp is None or "score" not in resp:
                        continue
                    scores[node_idx] = {
                        "node": int(resp["node"]),
                        "ip": str(resp.get("ip") or ip),
                        "score": float(resp["score"]),
                        "cpu": str(resp.get("cpu") or "unknown"),
                    }
                    if first_peer_time is None:
                        first_peer_time = time.time()
                    print(
                        f"Collected score ({len(scores)}/{total_nodes}): "
                        f"node {node_idx} ({ip}) = {scores[node_idx]['score']:.2f} MB/s [{scores[node_idx]['cpu']}]",
                        flush=True,
                    )

        if len(scores) < total_nodes:
            time.sleep(0.1)

    ordered = [scores[k] for k in sorted(scores)]
    assignment = assign_cluster_roles(
        ordered,
        coordinator_count=coordinator_count,
        strategy=strategy,
        total_nodes=total_nodes,
    )
    primary = assignment["coordinators"][0]
    decision: dict[str, Any] = {
        "status": "decided",
        "strategy": assignment["strategy"],
        "coordinator_count": assignment["coordinator_count"],
        "leader_node": int(primary["node"]),
        "leader_ip": str(primary["ip"]),
        "leader_score": float(primary["score"]),
        "leader_cpu": str(primary["cpu"]),
        "coordinators": assignment["coordinators"],
        "worker_to_shard": assignment["worker_to_shard"],
        "participants": ordered,
    }
    state.set_decision(decision)

    coord_desc = ", ".join(
        f"S{c['shard_index']}=node {c['node']} ({c['score']:.2f} MB/s, {len(c['worker_nodes'])}w)"
        for c in assignment["coordinators"]
    )
    print(
        f"Election decided ({len(ordered)}/{total_nodes} participants, strategy={assignment['strategy']}): {coord_desc}",
        flush=True,
    )

    # Push the immutable decision to all participants in parallel and retry any unacked
    # coordinators/peers until all K coordinators have acknowledged.
    self_node = int(self_entry["node"])
    coord_nodes = {int(c["node"]) for c in assignment["coordinators"]}
    other_coord_nodes = coord_nodes - {self_node}
    referee_is_coord = self_node in coord_nodes
    peer_ips: dict[int, str] = {
        int(item["node"]): str(item["ip"])
        for item in ordered
        if int(item["node"]) != self_node and item.get("ip")
    }

    def push_unacked(targets: list[tuple[int, str]]) -> None:
        if not targets:
            return
        with concurrent.futures.ThreadPoolExecutor(max_workers=min(20, len(targets))) as pool:
            future_map = {
                pool.submit(http_post_json, ip, port, "/decision", decision, 1.5): node_idx
                for node_idx, ip in targets
            }
            for fut in concurrent.futures.as_completed(future_map):
                node_idx = future_map[fut]
                if fut.result():
                    state.mark_acked(node_idx)

    push_unacked(list(peer_ips.items()))

    expected_acks = max(0, (len(ordered) - 1) if referee_is_coord else (total_nodes - 1))
    effective_wait = ack_wait_sec if referee_is_coord else min(ack_wait_sec, 5.0)
    ack_deadline = time.time() + effective_wait
    coord_deadline = time.time() + max(ack_wait_sec, 12.0)
    while time.time() < coord_deadline:
        with state._lock:
            acked_now = set(state.acked_nodes)
        missing_coords = [(n, peer_ips[n]) for n in other_coord_nodes if n not in acked_now and n in peer_ips]
        if missing_coords:
            push_unacked(missing_coords)
            time.sleep(0.25)
            continue
        if len(acked_now) >= expected_acks or time.time() >= ack_deadline:
            break
        missing_workers = [(n, ip) for n, ip in peer_ips.items() if n not in acked_now]
        if missing_workers:
            push_unacked(missing_workers)
        time.sleep(0.25)

    return decision


def detect_leader_via_github_api(total_nodes: int) -> dict[str, Any] | None:
    """Fallback for late-joining runners if referee already handed TCP port to FBuildWorker."""
    repo = os.environ.get("GITHUB_REPOSITORY")
    run_id = os.environ.get("GITHUB_RUN_ID")
    attempt = os.environ.get("GITHUB_RUN_ATTEMPT")
    if not repo or not run_id or not attempt:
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

    coord_steps = {
        "Prepare workspace and tools",
        "Build Go helpers",
        "Install FASTBuild",
        "Checkout MuseScore",
        "Restore Qt cache",
        "Configure and build with FASTBuild",
    }
    for job in data.get("jobs") or []:
        name = str(job.get("name") or "")
        if not name.startswith("node (") or not name.endswith(f"/{total_nodes})"):
            continue
        inner = name[len("node ("):-len(f"/{total_nodes})")]
        if not inner.isdigit():
            continue
        for step in job.get("steps") or []:
            if step.get("name") in coord_steps and step.get("status") in ("in_progress", "completed"):
                if step.get("conclusion") != "skipped":
                    leader = int(inner)
                    return {
                        "status": "decided",
                        "strategy": "fastest",
                        "coordinator_count": 1,
                        "leader_node": leader,
                        "leader_ip": "",
                        "leader_score": 0.0,
                        "leader_cpu": "unknown",
                        "watch_all_coordinators": True,
                        "coordinators": [
                            {
                                "shard_index": 1,
                                "node": leader,
                                "ip": "",
                                "score": 0.0,
                                "cpu": "unknown",
                                "worker_nodes": [],
                                "worker_speed_sum": 0.0,
                            }
                        ],
                        "worker_to_shard": {},
                        "participants": [],
                    }
    return None


def run_participant_election(
    node_idx: int,
    total_nodes: int,
    prefix: str,
    port: int,
    state: ElectionState | None = None,
    max_wait_sec: float = 90.0,
) -> dict[str, Any]:
    """Wait for pushed or polled election decision from referee node 1 (or GitHub API if late)."""
    start = time.time()
    deadline = start + max_wait_sec
    last_api_check = 0.0
    last_referee_contact = 0.0
    referee_ip = ""
    while time.time() < deadline:
        if state is not None and state.decision_event.wait(timeout=0.15):
            dec = state.get_decision()
            if dec.get("status") == "decided":
                return dec

        if not referee_ip:
            _, peers = get_tailscale_peers(prefix)
            referee_ip = peers.get(1, "")

        if referee_ip:
            resp = http_get_json(referee_ip, port, f"/decision?from={node_idx}", timeout=0.8)
            if resp and resp.get("status") == "decided":
                return resp
            if resp and resp.get("status") == "pending":
                last_referee_contact = time.time()
                if state is None:
                    time.sleep(0.15)
                continue

        now = time.time()
        referee_quiet = (last_referee_contact == 0.0) or ((now - last_referee_contact) >= 10.0)
        if referee_quiet and (now - start) >= 20.0 and (now - last_api_check) >= 5.0:
            last_api_check = now
            api_decision = detect_leader_via_github_api(total_nodes)
            if api_decision is not None:
                print(
                    f"Late joiner detected active coordinator via GitHub API: "
                    f"node {api_decision['leader_node']}/{total_nodes}",
                    flush=True,
                )
                return api_decision

        if state is None:
            time.sleep(0.15)

    raise RuntimeError(f"Timed out after {max_wait_sec:.0f}s waiting for election decision from referee node 1")


def write_summary(decision: dict[str, Any], total_nodes: int) -> None:
    """Append the cluster benchmark leaderboard and shard layout to GITHUB_STEP_SUMMARY."""
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if not summary_path:
        return

    participants = sorted(
        decision.get("participants") or [],
        key=lambda item: (-float(item["score"]), int(item["node"])),
    )
    if not participants:
        return

    scores = [float(item["score"]) for item in participants]
    best = max(scores)
    worst = min(scores)
    spread = best / worst if worst > 0 else 1.0

    coordinators = decision.get("coordinators") or []
    worker_to_shard = decision.get("worker_to_shard") or {}
    coord_by_node = {int(c["node"]): c for c in coordinators}
    strategy = str(decision.get("strategy") or "fastest")
    shard_count = int(decision.get("coordinator_count") or len(coordinators) or 1)

    lines = [
        "### Coordinator Election Leaderboard",
        f"- **Strategy**: `{strategy}` | **Coordinators**: `{shard_count}` | "
        f"**Participants**: `{len(participants)}/{total_nodes}` | "
        f"**Fastest / Slowest**: `{best:.2f}` / `{worst:.2f} MB/s` (`{spread:.2f}x`)",
    ]
    if coordinators:
        for coord in coordinators:
            label = "Primary" if int(coord["shard_index"]) == 1 else f"Secondary"
            job_name = format_node_job_name(int(coord["node"]), total_nodes)
            lines.append(
                f"- **Shard {coord['shard_index']} ({label})**: `{job_name}` "
                f"(`{float(coord['score']):.2f} MB/s`, `{coord['cpu']}`) — "
                f"`{len(coord.get('worker_nodes') or [])}` workers "
                f"(sum `{float(coord.get('worker_speed_sum') or 0.0):.2f} MB/s`)"
            )
    else:
        lines.append(
            f"- **Selected Coordinator**: `{format_node_job_name(int(decision['leader_node']), total_nodes)}` "
            f"(`{float(decision['leader_score']):.2f} MB/s`, `{decision['leader_cpu']}`)"
        )

    lines.extend(
        [
            "",
            "| Rank | Node | Score (MB/s) | CPU Model | Role |",
            "|---:|---|---:|---|---|",
        ]
    )
    leader_node = int(decision["leader_node"])
    for rank, item in enumerate(participants, start=1):
        n_idx = int(item["node"])
        if n_idx in coord_by_node:
            s_idx = int(coord_by_node[n_idx]["shard_index"])
            if shard_count == 1:
                role_label = "**Coordinator**"
            elif s_idx == 1:
                role_label = "**Primary (Shard 1)**"
            else:
                role_label = f"**Secondary (Shard {s_idx})**"
        elif n_idx == leader_node:
            role_label = "**Coordinator**"
        else:
            assigned_shard = worker_to_shard.get(str(n_idx))
            if shard_count > 1 and assigned_shard is not None:
                role_label = f"Worker (Shard {assigned_shard})"
            else:
                role_label = "Worker"
        lines.append(
            f"| {rank} | `{format_node_job_name(n_idx, total_nodes)}` | "
            f"`{float(item['score']):.2f}` | `{item['cpu']}` | {role_label} |"
        )
    lines.append("")

    with open(summary_path, "a", encoding="utf-8") as fh:
        fh.write("\n".join(lines) + "\n")


def resolve_node_outputs(
    decision: dict[str, Any],
    node_idx: int,
    total_nodes: int,
    prefix: str,
    self_score: float,
) -> dict[str, str]:
    """Compute workflow step outputs for the current node from an election decision."""
    coordinators = decision.get("coordinators") or []
    if not coordinators:
        coordinators = [
            {
                "shard_index": 1,
                "node": int(decision["leader_node"]),
                "ip": str(decision.get("leader_ip") or ""),
                "score": float(decision.get("leader_score") or 0.0),
                "cpu": str(decision.get("leader_cpu") or "unknown"),
                "worker_nodes": [],
                "worker_speed_sum": 0.0,
            }
        ]

    shard_count = len(coordinators)
    primary = coordinators[0]
    primary_node = int(primary["node"])
    primary_ip = str(primary.get("ip") or decision.get("leader_ip") or "")
    primary_job_name = (
        "__ALL_COORDINATORS__"
        if decision.get("watch_all_coordinators")
        else format_node_job_name(primary_node, total_nodes)
    )

    coord_by_shard = {int(c["shard_index"]): c for c in coordinators}
    coord_by_node = {int(c["node"]): c for c in coordinators}

    raw_scores = [max(0.01, float(c["score"])) for c in coordinators]
    sorted_scores = sorted(raw_scores)
    median_score = sorted_scores[len(sorted_scores) // 2]
    min_w = median_score * 0.85
    max_w = median_score * 1.15
    clamped_scores = [min(max_w, max(min_w, s)) for s in raw_scores]
    shard_weights = ",".join(f"{w:.2f}" for w in clamped_scores)
    secondary_job_names = ",".join(
        format_node_job_name(int(c["node"]), total_nodes)
        for c in coordinators
        if int(c["shard_index"]) > 1
    )

    if node_idx in coord_by_node:
        my_coord = coord_by_node[node_idx]
        role = "coordinator"
        shard_index = int(my_coord["shard_index"])
        is_primary = "true" if shard_index == 1 else "false"
        assigned_coord_job_name = format_node_job_name(node_idx, total_nodes)

        # Put this shard's affinity workers first, followed by other shards' workers
        # so FASTBuild automatically steals idle workers from finished shards.
        own_workers = [int(w) for w in (my_coord.get("worker_nodes") or [])]
        seen_workers = set(own_workers)
        overflow_workers: list[int] = []
        for other in coordinators:
            if int(other["shard_index"]) == shard_index:
                continue
            for w in other.get("worker_nodes") or []:
                w_int = int(w)
                if w_int not in seen_workers:
                    seen_workers.add(w_int)
                    overflow_workers.append(w_int)

        ordered_workers = own_workers + overflow_workers
        assigned_worker_hosts = ",".join(
            format_node_hostname(prefix, w_node, total_nodes)
            for w_node in ordered_workers
        )
        # List other Secondary coordinator IPs (never Primary, whose TCP 31264 runs shard_sync)
        # so active coordinators automatically use finished Secondaries once they start FBuildWorker.
        other_secondary_ips = ",".join(
            str(other["ip"])
            for other in coordinators
            if int(other["shard_index"]) > 1 and int(other["node"]) != node_idx and other.get("ip")
        )
    else:
        role = "worker"
        shard_index = 0
        is_primary = "false"
        worker_to_shard = decision.get("worker_to_shard") or {}
        assigned_shard = int(worker_to_shard.get(str(node_idx), 1))
        assigned_coord = coord_by_shard.get(assigned_shard, primary)
        assigned_coord_job_name = format_node_job_name(int(assigned_coord["node"]), total_nodes)
        assigned_worker_hosts = ""
        other_secondary_ips = ""

    return {
        "role": role,
        "is_primary": is_primary,
        "shard_index": str(shard_index),
        "shard_count": str(shard_count),
        "shard_weights": shard_weights,
        "strategy": str(decision.get("strategy") or "fastest"),
        "leader_node": str(primary_node),
        "leader_job_name": primary_job_name,
        "primary_node": str(primary_node),
        "primary_ip": primary_ip,
        "primary_job_name": primary_job_name,
        "assigned_coord_job_name": assigned_coord_job_name,
        "assigned_worker_hosts": assigned_worker_hosts,
        "other_secondary_ips": other_secondary_ips,
        "secondary_job_names": secondary_job_names,
        "self_score": f"{self_score:.2f}",
        "leader_score": f"{float(primary.get('score') or 0.0):.2f}",
    }


def main() -> int:
    node_idx = int(os.environ["NODE_INDEX"])
    total_nodes = int(os.environ["TOTAL_NODES"])
    prefix = os.environ["NODE_PREFIX"]
    port = int(os.environ.get("ELECTION_PORT", os.environ.get("FASTBUILD_PORT", "31264")))
    bench_sec = float(os.environ.get("ELECTION_BENCH_SECONDS", "0.5"))
    coordinator_count = int(os.environ.get("COORDINATOR_COUNT", "1"))
    strategy = os.environ.get("COORDINATOR_STRATEGY", "fastest")

    cpu_model = detect_cpu_model()
    score = run_cpu_benchmark(duration_sec=bench_sec)
    self_ip, _ = get_tailscale_peers(prefix)
    self_entry = {
        "node": node_idx,
        "ip": self_ip,
        "score": score,
        "cpu": cpu_model,
    }
    print(
        f"Local benchmark: {format_node_job_name(node_idx, total_nodes)} ({self_ip}) = "
        f"{score:.2f} MB/s [{cpu_model}]",
        flush=True,
    )

    state = ElectionState(self_entry)
    server = start_election_server(port, state)
    try:
        if node_idx == 1:
            decision = run_referee_election(
                self_entry=self_entry,
                total_nodes=total_nodes,
                prefix=prefix,
                port=port,
                state=state,
                coordinator_count=coordinator_count,
                strategy=strategy,
            )
        else:
            decision = run_participant_election(
                node_idx=node_idx,
                total_nodes=total_nodes,
                prefix=prefix,
                port=port,
                state=state,
            )
    finally:
        server.shutdown()
        server.server_close()

    outputs = resolve_node_outputs(decision, node_idx, total_nodes, prefix, score)

    if outputs["is_primary"] == "true":
        write_summary(decision, total_nodes)

    gh_output = os.environ.get("GITHUB_OUTPUT")
    if gh_output:
        with open(gh_output, "a", encoding="utf-8") as fh:
            for key, val in outputs.items():
                fh.write(f"{key}={val}\n")

    print(
        f"Role assigned: {outputs['role']} (primary={outputs['is_primary']}, "
        f"shard={outputs['shard_index']}/{outputs['shard_count']}, "
        f"strategy={outputs['strategy']}, coord={outputs['assigned_coord_job_name']})",
        flush=True,
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
