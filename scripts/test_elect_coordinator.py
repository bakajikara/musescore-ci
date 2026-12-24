#!/usr/bin/env python3
"""Unit tests for scripts/elect_coordinator.py."""

from __future__ import annotations

import os
import socket
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import elect_coordinator  # noqa: E402


def _free_tcp_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


class TestElectCoordinator(unittest.TestCase):
    def test_select_leader_highest_score_and_tie_break(self) -> None:
        entries = [
            {"node": 3, "ip": "100.0.0.3", "score": 12.5, "cpu": "A"},
            {"node": 1, "ip": "100.0.0.1", "score": 18.0, "cpu": "B"},
            {"node": 2, "ip": "100.0.0.2", "score": 18.0, "cpu": "C"},
        ]
        winner = elect_coordinator.select_leader(entries)
        self.assertEqual(winner["node"], 1)

        entries.append({"node": 5, "ip": "100.0.0.5", "score": 21.4, "cpu": "D"})
        winner2 = elect_coordinator.select_leader(entries)
        self.assertEqual(winner2["node"], 5)

    def test_parse_node_index(self) -> None:
        self.assertEqual(elect_coordinator.parse_node_index("fbn-123-1-01", "fbn-123-1-"), 1)
        self.assertEqual(elect_coordinator.parse_node_index("fbn-123-1-7", "fbn-123-1-"), 7)
        self.assertEqual(elect_coordinator.parse_node_index("FBN-123-1-20", "fbn-123-1-"), 20)
        self.assertIsNone(elect_coordinator.parse_node_index("fbn-123-1-0", "fbn-123-1-"))
        self.assertIsNone(elect_coordinator.parse_node_index("fbn-123-1-abc", "fbn-123-1-"))
        self.assertIsNone(elect_coordinator.parse_node_index("other-1", "fbn-123-1-"))

    def test_format_node_job_name_zero_pads_two_digit_clusters(self) -> None:
        self.assertEqual(elect_coordinator.format_node_job_name(1, 20), "node (01/20)")
        self.assertEqual(elect_coordinator.format_node_job_name(20, 20), "node (20/20)")
        self.assertEqual(elect_coordinator.format_node_job_name(3, 10), "node (03/10)")
        self.assertEqual(elect_coordinator.format_node_job_name(3, 8), "node (3/8)")
        self.assertEqual(elect_coordinator.format_node_job_name(1, 1), "node (1/1)")

    def test_cpu_benchmark_returns_positive_score(self) -> None:
        score = elect_coordinator.run_cpu_benchmark(duration_sec=0.2, workers=2)
        self.assertGreater(score, 0.0)

    def test_election_http_server_score_and_decision_acks(self) -> None:
        port = _free_tcp_port()
        self_entry = {"node": 1, "ip": "127.0.0.1", "score": 15.25, "cpu": "TestCPU"}
        state = elect_coordinator.ElectionState(self_entry)
        server = elect_coordinator.start_election_server(port, state)
        try:
            got_score = elect_coordinator.http_get_json("127.0.0.1", port, "/score")
            self.assertEqual(got_score, self_entry)

            pending = elect_coordinator.http_get_json("127.0.0.1", port, "/decision?from=2")
            self.assertEqual(pending, {"status": "pending"})
            self.assertEqual(state.acked_count(), 0)

            decision = {
                "status": "decided",
                "leader_node": 2,
                "leader_ip": "100.0.0.2",
                "leader_score": 22.5,
                "leader_cpu": "FastCPU",
                "participants": [self_entry],
            }
            state.set_decision(decision)

            decided2 = elect_coordinator.http_get_json("127.0.0.1", port, "/decision?from=2")
            self.assertEqual(decided2["status"], "decided")
            self.assertEqual(decided2["leader_node"], 2)
            self.assertEqual(state.acked_count(), 1)

            # Duplicate ack from node 2 must not double-count.
            elect_coordinator.http_get_json("127.0.0.1", port, "/decision?from=2")
            self.assertEqual(state.acked_count(), 1)

            elect_coordinator.http_get_json("127.0.0.1", port, "/decision?from=3")
            self.assertEqual(state.acked_count(), 2)
        finally:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
