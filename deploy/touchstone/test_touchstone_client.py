#!/usr/bin/env python3
"""Unit tests for AEGIS Touchstone REST API client against a mock Touchstone HTTP server."""

from __future__ import annotations

import base64
import http.server
import json
import os
import sys
import tempfile
import threading
import unittest
from typing import Any, Dict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import touchstone_client as tc  # noqa: E402


class MockTouchstoneState:
    def __init__(self, statuses: list[str]) -> None:
        self.expected_user = "ci-tester"
        self.expected_pass = "super-secret"
        self.issued_key = "ts-session-key-123"
        self.statuses = list(statuses)
        self.poll_idx = 0
        self.last_test_setup = ""


def make_handler(state: MockTouchstoneState):
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, format: str, *args: Any) -> None:  # noqa: A003
            return

        def _write_json(self, code: int, payload: Dict[str, Any], headers: Dict[str, str] | None = None) -> None:
            raw = json.dumps(payload).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            for k, v in (headers or {}).items():
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(raw)

        def do_POST(self) -> None:  # noqa: N802
            length = int(self.headers.get("Content-Length", "0"))
            body = json.loads(self.rfile.read(length).decode("utf-8")) if length else {}

            if self.path == "/touchstone/api/authenticate":
                auth = self.headers.get("Authorization", "")
                want_basic = "Basic " + base64.b64encode(
                    f"{state.expected_user}:{state.expected_pass}".encode("utf-8")
                ).decode("ascii")
                if auth != want_basic:
                    self._write_json(401, {"error": "invalid credentials"})
                    return
                self._write_json(200, {"apiKey": state.issued_key}, {"API-Key": state.issued_key})
                return

            if self.path == "/touchstone/api/testExecution":
                if self.headers.get("API-Key") != state.issued_key:
                    self._write_json(403, {"error": "missing or invalid API-Key"})
                    return
                state.last_test_setup = body.get("testSetup", "")
                self._write_json(201, {"executionId": "exec-9001", "status": "Queued"})
                return

            self._write_json(404, {"error": f"unknown POST path {self.path}"})

        def do_GET(self) -> None:  # noqa: N802
            if self.headers.get("API-Key") != state.issued_key:
                self._write_json(403, {"error": "missing or invalid API-Key"})
                return

            if self.path == "/touchstone/api/testExecution/exec-9001":
                idx = min(state.poll_idx, len(state.statuses) - 1)
                st = state.statuses[idx]
                state.poll_idx += 1
                self._write_json(200, {"executionId": "exec-9001", "status": st})
                return

            if self.path == "/touchstone/api/testExecution/exec-9001/detail":
                self._write_json(200, {"executionId": "exec-9001", "passedCount": 42, "failedCount": 0})
                return

            self._write_json(404, {"error": f"unknown GET path {self.path}"})

    return Handler


class TouchstoneClientTests(unittest.TestCase):
    def _with_server(self, statuses: list[str]):
        state = MockTouchstoneState(statuses)
        srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), make_handler(state))
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        return srv, state, f"http://127.0.0.1:{srv.server_port}/touchstone/api"

    def test_authenticate_launch_poll_and_detail(self) -> None:
        srv, state, api_url = self._with_server(["Queued", "Running", "Passed"])
        try:
            with tempfile.TemporaryDirectory() as tmp:
                rc = tc.main(
                    [
                        "--mode",
                        "cloud",
                        "--touchstone-api-url",
                        api_url,
                        "--touchstone-username",
                        "ci-tester",
                        "--touchstone-password",
                        "super-secret",
                        "--test-setup",
                        "Flint-R4-Setup",
                        "--poll-interval",
                        "0.01",
                        "--out-dir",
                        tmp,
                    ]
                )
                self.assertEqual(rc, 0)
                self.assertEqual(state.last_test_setup, "Flint-R4-Setup")
                with open(os.path.join(tmp, "touchstone-cloud-execution.json"), encoding="utf-8") as rf:
                    saved = json.load(rf)
                self.assertEqual(saved["status"], "Passed")
                self.assertEqual(saved["detail"]["passedCount"], 42)
        finally:
            srv.shutdown()
            srv.server_close()

    def test_warnings_policy_and_failure_statuses(self) -> None:
        srv, state, api_url = self._with_server(["Passed with Warnings"])
        try:
            with self.assertRaises(tc.TouchstoneClientError):
                tc.monitor_touchstone_execution(api_url, state.issued_key, "exec-9001", poll_interval=0.01, allow_warnings=False)
            res = tc.monitor_touchstone_execution(api_url, state.issued_key, "exec-9001", poll_interval=0.01, allow_warnings=True)
            self.assertEqual(res["status"], "Passed with Warnings")
        finally:
            srv.shutdown()
            srv.server_close()

        srv_fail, state_fail, api_fail = self._with_server(["Running", "Failed"])
        try:
            with self.assertRaises(tc.TouchstoneClientError):
                tc.monitor_touchstone_execution(api_fail, state_fail.issued_key, "exec-9001", poll_interval=0.01)
        finally:
            srv_fail.shutdown()
            srv_fail.server_close()

    def test_auth_failure_raises(self) -> None:
        srv, _, api_url = self._with_server(["Passed"])
        try:
            with self.assertRaises(tc.TouchstoneClientError):
                tc.authenticate_touchstone(api_url, "wrong", "bad")
        finally:
            srv.shutdown()
            srv.server_close()


if __name__ == "__main__":
    unittest.main()
