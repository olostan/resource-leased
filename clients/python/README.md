# rlease

Take turns on shared GPUs and model servers. This is the Python client of
[resource-leased](https://github.com/olostan/resource-leased), a small local
daemon for Linux, macOS and Windows; install and start that first. No
dependencies.

```sh
pip install rlease
```

```python
import rlease

try:
    with rlease.lease("llm", use="qwen4", wait="5m", priority="low") as held:
        ...  # call the model; stop if held.lost.is_set()
except rlease.Busy:
    ...      # someone else has it: try later
```

The lease is bound to an open connection, so it ends with the block or with your
process. There is no token or PID to manage.

## Your own GPU work

```python
with rlease.lease("gpu0", wait="30m", ttl="20m") as held:
    os.environ.update(held.device_env)  # before importing torch
    import torch
    ...
```

A CUDA context keeps memory until the process exits, so do GPU work in a process
that ends with the lease.

## Options

| Argument | Meaning |
|---|---|
| `use` | what it is for, e.g. a model; equal values share a shared resource |
| `wait` | queue this long if busy (seconds or `"5m"`); default: fail at once |
| `ttl` | expected duration, shown to others; the lease does not expire |
| `priority` | `"low"`, `"normal"` (default) or `"high"`; never interrupts a holder |
| `owner` | label others see |
| `on_queued` | called with your queue position |

`rlease.resources()` lists what exists; match `endpoint` to the server you call.

## Errors

All derive from `rlease.Error`. After any of them, do not use the resource.

| Error | Meaning |
|---|---|
| `Busy` | held by someone else |
| `Unavailable` | no daemon reachable |
| `Refused` | unknown resource, bad value or failed unload command |

`held.lost` is set if the daemon takes the lease away, for example by
restarting. Long jobs should check it between units of work.

## Connecting

```python
client = rlease.Client()                            # the local daemon
client = rlease.Client("/path/to.sock")
client = rlease.Client(url="http://127.0.0.1:17420")
client = rlease.Client(enabled=False)               # no daemon: always grants
with client.lease("gpu0"):
    ...
```

By default the client uses `$RLEASE_SOCKET` or `$RLEASE_URL` if set, else your
own daemon, else the system-wide one. On Windows, where Python has no Unix
sockets, it uses `http://127.0.0.1:17420`.

`enabled=False` is for hosts where nothing is shared. It is never chosen
automatically: a missing daemon raises `Unavailable`.
