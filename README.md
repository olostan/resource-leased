# resource-leased

[![CI](https://github.com/olostan/resource-leased/actions/workflows/ci.yml/badge.svg)](https://github.com/olostan/resource-leased/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

A small local daemon (and its CLI, `rlease`) that lets independent projects,
scripts and AI agents take turns on scarce resources: `gpu0`, `gpu1`, a
`llama.cpp` endpoint, anything you name.

Leases are **cooperative**: nothing stops a program from using a GPU without
asking. A TTL is an **estimate shown to others** and never expires a lease.
A lease ends when it is released, when its owner process exits, or (for
stream-bound leases) when its connection closes.

## Client libraries

```python
import rlease                      # pip install rlease (after the first release)

with rlease.lease("llm", use="qwen4", wait="5m") as held:
    ...                            # call the model
```

```go
lease, err := rlease.New().Acquire(ctx, rlease.Request{Resource: "llm", Use: "qwen4", Wait: 5 * time.Minute})
if err != nil {
    return err                     // errors.Is(err, rlease.ErrBusy): try later
}
defer lease.Release()
```

See [clients/python](clients/python/README.md) and the
[Go package](rlease/rlease.go) (`go get github.com/olostan/resource-leased/rlease`).

## Quickstart

Linux only; needs Go 1.22+ and a systemd user session for `install`.

```sh
git clone https://github.com/olostan/resource-leased && cd resource-leased
make test
make install        # builds, then runs `resource-leased install`
rlease status
```

`install` copies the binary to `~/.local/bin/`, symlinks `rlease`, creates the
config if missing, writes `~/.config/systemd/user/resource-leased.service`,
enables and starts it, and prints Fish hints. `rlease uninstall` reverses it and
keeps the config.

```sh
token=$(rlease acquire gpu0 --ttl 30m --wait 10m --owner train) || exit $?
# ... use the GPU ...
rlease release gpu0 --token "$token"
```

| Command | Notes |
|---|---|
| `acquire <res> [--use] [--ttl] [--wait] [--owner] [--pid] [--json]` | prints the token; no `--wait` means fail at once |
| `release <res> [--token \| --pid] [--json]` | idempotent; never releases someone else's lease by pid |
| `renew <res> [--ttl] [--token \| --pid] [--json]` | new ETA is now + ttl |
| `resources [--json]` | what can be leased: names, aliases, endpoints |
| `status [--json]` | holders, ETAs, and who is queued |
| `events` | follow queue and lease events as JSON lines |
| `stats [--since 24h] [--json]` | usage per resource, use and owner |
| `reload` | re-read the config, keeping leases and the queue |
| `version` | client and daemon versions |
| `daemon` | foreground server |

Exit codes: `0` success, `75` busy or wait timed out, `1` error.

**`--pid` defaults to the parent process of `rlease`**, normally your shell or
script; subshells such as `$(...)` and pipelines are skipped. If that process
exits, the lease is reclaimed. Pass `--pid` when:

- a wrapper such as `sudo`, `timeout`, `env` or `xargs` launches `rlease`, since
  it is the parent and exits early;
- a background `( ... ) &` block should own the lease and outlive the script:
  use `--pid $BASHPID`.

## Configuration

`~/.config/resource-leased/config.yaml` (JSON also works); see
[configs/config.example.yaml](configs/config.example.yaml). Unknown resource
names are rejected. `env` is only a hint returned to callers; check the GPU
numbering against `nvidia-smi -L` (set `CUDA_DEVICE_ORDER=PCI_BUS_ID` to make
CUDA use the same order).

After editing, run `rlease reload` (or `systemctl --user reload
resource-leased`, and check the journal). Leases and the queue are kept. A file
with an error changes nothing, and so does removing a resource, or changing its
`requires`, while it is held or waited for. New `http` or `socket` values need a
restart.

### Letting tools find a resource

```yaml
  llm:
    endpoint: "http://127.0.0.1:8080"
    labels: {kind: llm}
```

Both appear in `rlease status --json`, so a tool that knows which server it
calls can find the resource to lease. `endpoint` is plain text to the daemon:
`localhost` and `127.0.0.1` are not treated as equal, and it must not contain
credentials.

## Model servers: several resources, shared by use

A model that spans both GPUs, used by several tools at once:

```yaml
resources:
  # gpu0 and gpu1 as above, plus:
  llm:
    requires: [gpu0, gpu1]
    shared_by: use
    unload: ["/usr/bin/python3", "-I", "/home/you/.config/resource-leased/llama-unload.py", "http://127.0.0.1:8080"]
```

```sh
rlease acquire llm --use qwen4 --ttl 5m
```

- **`requires`** takes all listed resources at once, or none. A lease on `llm`
  makes `gpu0` and `gpu1` busy, and a lease on either GPU blocks `llm`.
- **`shared_by: use`** lets leases with the same `--use` run side by side. A
  different value waits. Without `--use` the lease is exclusive.
- **Fairness:** one first-come queue covers all resources. Once someone waits
  for a GPU, later `qwen4` users queue behind them.
- **`unload`** runs before `gpu0` or `gpu1` is granted to anyone not leasing
  `llm`, because releasing a lease does not unload a model. If it fails or takes
  over 60s, the acquire fails and nothing is held. It runs with the daemon's
  environment plus `RLEASE_RESOURCE` and `RLEASE_COMPOSITE`, without a shell.

For llama.cpp in router mode, copy
[configs/llama-unload.py](configs/llama-unload.py) to the path in `unload`. It
unloads every loaded model. If the server needs a key, set `LLAMA_API_KEY` with
`systemctl --user edit resource-leased`.

The lease does not load or pick the model: your request to the server does.
Tools that call the server without leasing are not held back, and can reload a
model while someone else holds a GPU.

## Queue and notifications

`--wait` puts you in a first-come queue. While waiting, the CLI reports your
place on stderr, and it returns as soon as the lease is yours:

```console
$ rlease acquire gpu0 --wait 1h && notify-send "gpu0 is yours"
queued for gpu0: position 2, waiting for "train" on gpu0, est. release in: ~12m 0s
```

`rlease status` lists the queue, and `rlease events` follows it. Over HTTP, use
`"progress": true` on acquire, or `GET /v1/events` ([docs/API.md](docs/API.md)).

You keep your place only while the request stays connected: after a timeout you
join again at the back. For long queues, use a long `--wait` and run the command
in the background.

### Priorities

`--priority high|normal|low` sets your place in the queue: higher goes first,
first come within a level. Give background jobs `low` and interactive work
`high`.

Priority never interrupts a holder, so background jobs should lease per unit of
work and release in between. A steady stream of higher requests can keep a `low`
one waiting until its `--wait` runs out.

## Usage telemetry

Everything stays on your machine; nothing is sent anywhere.

- `rlease stats --since 168h`: leases, time held, average and longest wait,
  overruns (held past the ETA), reclaimed, rejected (busy, no wait) and gave up
  (left the queue), per resource, use and owner. Held time is counted when a
  lease ends.
- `http://127.0.0.1:17420/metrics`: Prometheus format. Counters restart with the
  daemon.
- History: `~/.local/state/resource-leased/history.jsonl` (mode 0600, no lease
  tokens, rotated at 10 MB, one old file kept). Set `history_file: ""` to
  disable it.

Give each tool a stable `--owner` so the numbers group well.

## Service

```sh
systemctl --user status resource-leased
rlease reload                                # apply config changes
systemctl --user restart resource-leased     # drops all leases, see below
journalctl --user -u resource-leased -f      # acquire/release/reclaim log
loginctl enable-linger "$USER"               # keep running while logged out
```

## Limitations

- **Leases are held in memory.** A daemon restart (not a reload) forgets them while their
  owners keep working. Check `rlease status` first. `install` will not restart
  a daemon that has active leases.
- Not a security boundary: status and busy replies include tokens.
- A process that holds a shared lease and asks for another may wait behind a
  queued request that is itself waiting for the first. Ask once per unit of work.
- Holding two resources and waiting can deadlock. Acquire in a fixed order, or
  use `--wait` with a finite duration (there is no infinite wait).
- PIDs are read from the daemon's `/proc`. A process in a container or another
  PID namespace must use a stream-bound lease (`hold_connection`).

## Troubleshooting

| Symptom | Fix |
|---|---|
| `cannot reach daemon` | `systemctl --user status resource-leased`; check `--socket` / `$RLEASE_SOCKET` |
| Lease vanishes after a few seconds | the owner pid exited (often a one-off shell); pass `--pid` of a long-lived process |
| `another daemon is already serving` | a daemon is already running; use it or stop it |
| `http 127.0.0.1:17420: address already in use` | change `http:` in the config, or set it to `""` |
| `parent process is init` | pass `--pid` |

See [docs/API.md](docs/API.md), [docs/INTEGRATION.md](docs/INTEGRATION.md) and
[AGENTS.md](AGENTS.md).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE). Copyright 2026 Valentyn Shybanov.
