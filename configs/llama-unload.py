#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Valentyn Shybanov
"""Unload every model from a llama.cpp router, so its GPU memory is free.

usage: llama-unload.py [http://127.0.0.1:8080]

Set LLAMA_API_KEY if the server requires one. A server that is not running
holds no memory, so a refused connection counts as success.
"""
import json
import os
import sys
import urllib.error
import urllib.request

BASE = (sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:8080").rstrip("/")


def call(path, body=None):
    headers = {"Content-Type": "application/json"}
    if os.environ.get("LLAMA_API_KEY"):
        headers["Authorization"] = "Bearer " + os.environ["LLAMA_API_KEY"]
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(BASE + path, data=data, headers=headers)
    # No proxies: this is a local server.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(request, timeout=45) as response:
        return json.load(response)


def main():
    try:
        models = call("/models")["data"]
    except urllib.error.URLError as e:
        if isinstance(e.reason, ConnectionRefusedError):
            return
        raise
    for model in models:
        # Models without a status are not managed by a router: fail loudly.
        if model["status"]["value"] != "unloaded":
            # wait=1: reply only after the process has exited.
            call("/models/unload?wait=1", {"model": model["id"]})
            print("unloaded", model["id"])


if __name__ == "__main__":
    try:
        main()
    except Exception as e:  # one line: it ends up in the caller's error message
        sys.exit(f"llama-unload: {type(e).__name__}: {e}")
