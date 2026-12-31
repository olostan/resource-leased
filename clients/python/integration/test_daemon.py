# Copyright 2026 Valentyn Shybanov
# SPDX-License-Identifier: Apache-2.0
"""Run against a real daemon. CI starts one; see .github/workflows/ci.yml.

Needs RLEASE_INTEGRATION_SOCKET (or RLEASE_INTEGRATION_URL) pointing at a throwaway daemon whose config has
"gpu0" and "llm" (requires gpu0, shared_by use). Never point it at a daemon in use.
"""

import os
import sys
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))
import rlease  # noqa: E402

SOCKET = os.environ.get("RLEASE_INTEGRATION_SOCKET")
URL = os.environ.get("RLEASE_INTEGRATION_URL")


@unittest.skipUnless(SOCKET or URL, "no throwaway daemon")
class DaemonTest(unittest.TestCase):
    def test_share_busy_queue_release(self):
        client = rlease.Client(SOCKET, url=URL)
        self.assertIn("llm", [r["name"] for r in client.resources()])
        with client.lease("llm", use="a") as first, client.lease("llm", use="a", ttl="1m"):
            with self.assertRaises(rlease.Busy), client.lease("gpu0"):
                self.fail("granted")
            positions = []
            with self.assertRaises(rlease.Busy), client.lease(
                "gpu0", wait=0.3, on_queued=positions.append
            ):
                self.fail("granted")
            self.assertEqual(positions, [1])
            self.assertFalse(first.lost.is_set())
        with client.lease("gpu0"):  # free again as soon as the blocks end
            pass
        with self.assertRaises(rlease.Refused), client.lease("nope"):
            self.fail("granted")


if __name__ == "__main__":
    unittest.main()
