# Copyright 2026 Valentyn Shybanov
# SPDX-License-Identifier: Apache-2.0
"""Tests against a fake daemon that each test starts on a temporary socket."""

import http.server
import json
import os
import socket
import socketserver
import sys
import tempfile
import threading
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))
import rlease  # noqa: E402

GRANT = {"acquired": True, "lease": {"lease_id": "t1", "resource": "gpu0"},
         "env": {"CUDA_VISIBLE_DEVICES": "0", "OTHER": "x"}}


class Fake(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _json(self, status, value):
        data = json.dumps(value).encode() + b"\n"
        self.send_response(status)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self._json(200, {"resources": [{"name": "gpu0"}]})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.requests.append((self.path, body))
        if self.path == "/v1/release":
            self.server.released.set()
            return self._json(200, {"released": True})
        status, lines, hold = self.server.script
        self.send_response(status)
        self.send_header("Connection", "close")
        self.end_headers()
        for line in lines:
            self.wfile.write(json.dumps(line).encode() + b"\n")
        self.wfile.flush()
        if hold:  # keep the lease stream open until release or a forced loss
            self.server.released.wait(10)
        self.close_connection = True


class ClientTest(unittest.TestCase):
    def setUp(self):
        if hasattr(socket, "AF_UNIX") and hasattr(socketserver, "ThreadingUnixStreamServer"):
            # Short, because macOS limits socket paths to 104 bytes.
            directory = tempfile.TemporaryDirectory(prefix="rl")
            self.addCleanup(directory.cleanup)
            path = os.path.join(directory.name, "s.sock")
            self.server = socketserver.ThreadingUnixStreamServer(path, Fake)
            self.client = rlease.Client(path)
        else:  # Windows: the client uses HTTP there
            self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fake)
            self.client = rlease.Client(url=f"http://127.0.0.1:{self.server.server_port}")
        self.server.daemon_threads = True
        self.server.requests, self.server.released = [], threading.Event()
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def script(self, status, *lines, hold=False):
        self.server.script = (status, lines, hold)

    def test_grant_queue_and_release(self):
        self.script(200, {"queued": True, "position": 2}, GRANT, hold=True)
        positions = []
        with self.client.lease("gpu0", use="m", wait="1m", ttl=90, priority="low",
                               owner="me", on_queued=positions.append) as held:
            self.assertEqual((held.id, held.resource), ("t1", "gpu0"))
            self.assertEqual(held.device_env, {"CUDA_VISIBLE_DEVICES": "0"})
            self.assertFalse(held.lost.is_set())
        self.assertEqual(positions, [2])
        (path, sent), (release_path, release) = self.server.requests
        self.assertEqual(path, "/v1/acquire")
        self.assertEqual((sent["wait"], sent["ttl"], sent["priority"], sent["use"], sent["owner"]),
                         ("60.000000s", "90.000000s", "low", "m", "me"))
        self.assertTrue(sent["hold_connection"] and sent["progress"])
        self.assertEqual((release_path, release), ("/v1/release", {"resource": "gpu0", "token": "t1"}))
        self.assertFalse(held.lost.is_set(), "our own release is not a loss")

    def test_lost(self):
        self.script(200, GRANT, {"released": True})
        with self.client.lease("gpu0") as held:
            self.assertTrue(held.lost.wait(5))

    def test_released_even_if_the_block_raises(self):
        self.script(200, GRANT, hold=True)
        with self.assertRaises(KeyError), self.client.lease("gpu0"):
            raise KeyError
        self.assertTrue(self.server.released.is_set())

    def test_errors(self):
        for status, error, expected in [
            (409, "busy", rlease.Busy),
            (200, "busy", rlease.Busy),
            (503, "shutting_down", rlease.Unavailable),
            (404, "unknown_resource", rlease.Refused),
            (502, "unload_failed", rlease.Refused),
        ]:
            self.script(status, {"error": error, "message": "why", "lease": {"lease_id": "other"}})
            with self.assertRaises(expected) as caught, self.client.lease("gpu0"):
                self.fail("granted")
            self.assertNotIn("other", str(caught.exception))
        self.script(200)
        with self.assertRaises(rlease.Unavailable), self.client.lease("gpu0"):
            self.fail("granted")

    def test_unreachable_and_disabled(self):
        with self.assertRaises(rlease.Unavailable), rlease.Client("/nonexistent/s").lease("gpu0"):
            self.fail("granted")
        with rlease.Client("/nonexistent/s", enabled=False).lease("gpu0") as held:
            self.assertEqual(held.env, {})

    def test_resources_and_durations(self):
        self.assertEqual(self.client.resources(), [{"name": "gpu0"}])
        self.assertEqual(rlease._seconds("1h30m"), 5400)
        self.assertEqual(rlease._seconds("0"), 0)
        for bad in ("5", "x", "m"):
            with self.assertRaises(ValueError):
                rlease._seconds(bad)


if __name__ == "__main__":
    unittest.main()
