# Copyright 2026 Valentyn Shybanov
# SPDX-License-Identifier: Apache-2.0
"""Take turns on shared GPUs and model servers through a resource-leased daemon.

    import rlease

    with rlease.lease("llm", use="qwen4", wait="5m") as held:
        ...  # call the model

The lease is bound to an open connection: it ends when the block does, or when
your process exits. Leases are cooperative scheduling, not isolation.
"""

from __future__ import annotations

import contextlib
import http.client
import json
import os
import socket
import sys
import threading
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from urllib.parse import urlsplit

__version__ = "0.1.0"
__all__ = ["Busy", "Client", "Error", "Lease", "Refused", "Unavailable", "lease", "resources"]

_DEVICE_VARIABLES = (
    "CUDA_VISIBLE_DEVICES",
    "CUDA_DEVICE_ORDER",
    "ROCR_VISIBLE_DEVICES",
    "HIP_VISIBLE_DEVICES",
    "NVIDIA_VISIBLE_DEVICES",
)
# Unload commands may run for a while after the queue wait is over.
_UNLOAD_MARGIN = 90.0


class Error(Exception):
    """Base of all errors. Do not use the resource after any of them."""


class Busy(Error):
    """Someone else holds the resource. A delay, not a failure."""


class Unavailable(Error):
    """The daemon cannot be reached or stopped answering."""


class Refused(Error):
    """Unknown resource, invalid value or failed unload command."""


@dataclass
class Lease:
    """A granted lease. Stop using the resource once ``lost`` is set."""

    id: str
    resource: str
    env: dict[str, str] = field(default_factory=dict)
    lost: threading.Event = field(default_factory=threading.Event)

    @property
    def device_env(self) -> dict[str, str]:
        """Only the entries of ``env`` that select devices."""
        return {k: v for k, v in self.env.items() if k in _DEVICE_VARIABLES}


def _default_socket() -> str:
    if path := os.environ.get("RLEASE_SOCKET"):
        return path
    if runtime := os.environ.get("XDG_RUNTIME_DIR"):
        return os.path.join(runtime, "resource-leased.sock")
    path = f"/run/user/{os.getuid()}/resource-leased.sock"
    return path if os.path.exists(path) else f"/tmp/resource-leased-{os.getuid()}.sock"


class _UnixConnection(http.client.HTTPConnection):
    def __init__(self, path: str, timeout: float) -> None:
        super().__init__("localhost", timeout=timeout)
        self._path = path

    def connect(self) -> None:
        # Do not talk to another user's socket in the shared /tmp.
        if os.lstat(self._path).st_uid != os.getuid():
            raise PermissionError(f"{self._path} is owned by another user")
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self._path)


def _seconds(value: float | str | None) -> float:
    """Seconds from a number or a duration such as "90s", "5m" or "1h30m"."""
    if value is None or value == "":
        return 0.0
    if not isinstance(value, str):
        return float(value)
    total, number = 0.0, ""
    units = {"h": 3600.0, "m": 60.0, "s": 1.0}
    for char in value:
        if char.isdigit() or char == ".":
            number += char
        elif char in units and number:
            total, number = total + float(number) * units[char], ""
        else:
            raise ValueError(f"bad duration {value!r}")
    if number and number != "0":
        raise ValueError(f"bad duration {value!r}: missing unit")
    return total


class Client:
    """Connection settings.

    ``socket_path`` defaults to the daemon's. ``url`` (for example
    ``http://127.0.0.1:17420``) uses HTTP instead. ``enabled=False`` grants
    everything without a daemon, for hosts where nothing is shared; it is never
    chosen automatically.
    """

    def __init__(
        self, socket_path: str | None = None, *, url: str | None = None, enabled: bool = True
    ) -> None:
        self._socket_path = socket_path
        self._url = url
        self.enabled = enabled

    def _connection(self, timeout: float) -> http.client.HTTPConnection:
        if self._url:
            parts = urlsplit(self._url)
            return http.client.HTTPConnection(parts.hostname or "", parts.port, timeout=timeout)
        return _UnixConnection(self._socket_path or _default_socket(), timeout)

    def _call(self, method: str, path: str, body: dict | None = None) -> dict:
        connection = self._connection(10)
        try:
            connection.request(method, path, None if body is None else json.dumps(body))
            response = connection.getresponse()
            data = response.read()
            if response.status != 200:
                raise Unavailable(f"{path}: HTTP {response.status}")
            return json.loads(data)
        except (OSError, http.client.HTTPException, ValueError) as error:
            raise Unavailable(f"cannot reach resource-leased: {error}") from error
        finally:
            connection.close()

    def resources(self) -> list[dict]:
        """What can be leased. Match "endpoint" to the server you call."""
        return self._call("GET", "/v1/status")["resources"] if self.enabled else []

    @contextlib.contextmanager
    def lease(
        self,
        resource: str,
        *,
        use: str = "",
        wait: float | str = 0,
        ttl: float | str | None = None,
        priority: str = "normal",
        owner: str = "",
        on_queued: Callable[[int], None] | None = None,
    ) -> Iterator[Lease]:
        """Hold ``resource`` for the duration of the block.

        ``use`` names what it is for, such as a model; equal values share a
        shared resource. ``wait`` queues for that long (seconds or "5m") and
        ``on_queued`` receives your position. ``ttl`` is only an estimate
        others see. ``priority`` ("low", "normal", "high") orders the queue but
        never interrupts a holder, so lease one unit of work at a time.
        """
        if not self.enabled:
            yield Lease(id="", resource=resource)
            return
        wait_seconds, ttl_seconds = _seconds(wait), _seconds(ttl)
        request = {
            "resource": resource,
            "use": use,
            "owner": owner or "python:" + os.path.basename(sys.argv[0] or "python"),
            "priority": priority,
            "hold_connection": True,
            "progress": True,
        }
        if wait_seconds:
            request["wait"] = f"{wait_seconds:f}s"
        if ttl_seconds:
            request["ttl"] = f"{ttl_seconds:f}s"

        connection = self._connection(wait_seconds + _UNLOAD_MARGIN)
        try:
            connection.request("POST", "/v1/acquire", json.dumps(request))
            stream = connection.sock
            response = connection.getresponse()
            reply = self._await_grant(response, on_queued)
        except Error:
            connection.close()
            raise
        except (OSError, http.client.HTTPException, ValueError) as error:
            connection.close()
            raise Unavailable(f"cannot reach resource-leased: {error}") from error
        except BaseException:  # e.g. Ctrl-C while queued: withdraw
            connection.close()
            raise

        held = Lease(
            id=reply["lease"]["lease_id"],
            resource=reply["lease"]["resource"],
            env={k: str(v) for k, v in (reply.get("env") or {}).items()},
        )
        stream.settimeout(None)
        releasing = threading.Event()

        def watch() -> None:
            # Another line, or the end of the stream, means the lease is gone.
            with contextlib.suppress(OSError, http.client.HTTPException, ValueError, AttributeError):
                response.readline()
            if not releasing.is_set():
                held.lost.set()

        watcher = threading.Thread(target=watch, daemon=True)
        watcher.start()
        try:
            yield held
        finally:
            releasing.set()
            # An explicit release is complete when it returns. If it fails,
            # closing the stream releases anyway.
            with contextlib.suppress(Unavailable):
                self._call("POST", "/v1/release", {"resource": held.resource, "token": held.id})
            with contextlib.suppress(OSError):
                stream.shutdown(socket.SHUT_RDWR)
            watcher.join(timeout=5)
            response.close()
            connection.close()

    @staticmethod
    def _await_grant(
        response: http.client.HTTPResponse, on_queued: Callable[[int], None] | None
    ) -> dict:
        while line := response.readline():
            reply = json.loads(line)
            if reply.get("queued"):
                if on_queued:
                    on_queued(reply.get("position", 0))
                continue
            if reply.get("acquired"):
                return reply
            # Messages only: busy replies carry other owners' tokens.
            error, message = reply.get("error"), reply.get("message", "refused")
            if error == "busy":
                raise Busy(message)
            if error == "shutting_down":
                raise Unavailable(message)
            raise Refused(message)
        raise Unavailable("connection closed before a grant")


def lease(resource: str, **options) -> contextlib.AbstractContextManager[Lease]:
    """``Client().lease(...)`` on the default socket."""
    return Client().lease(resource, **options)


def resources() -> list[dict]:
    """``Client().resources()`` on the default socket."""
    return Client().resources()
