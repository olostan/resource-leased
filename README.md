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
| `acquire <res> [--ttl] [--wait] [--owner] [--pid] [--json]` | prints the token; no `--wait` means fail at once |
| `release <res> [--token \| --pid] [--json]` | idempotent; never releases someone else's lease by pid |
| `renew <res> [--ttl] [--token \| --pid] [--json]` | new ETA is now + ttl |
| `status [--json]` | holders, ETAs, queue lengths |
| `daemon` | foreground server |

Exit codes: `0` success, `75` busy or wait timed out, `1` error.

**`--pid` defaults to the parent process of `rlease`**, normally your shell. If
that process exits, the lease is reclaimed. Wrappers such as `sudo`, `timeout`
or `xargs` are the parent when they launch `rlease`; pass `--pid` then.

## Configuration

`~/.config/resource-leased/config.yaml` (JSON also works); see
[configs/config.example.yaml](configs/config.example.yaml). Unknown resource
names are rejected. `env` is only a hint returned to callers; check the GPU
numbering against `nvidia-smi -L` (set `CUDA_DEVICE_ORDER=PCI_BUS_ID` to make
CUDA use the same order). Restart the service after editing.

## Service

```sh
systemctl --user status resource-leased
systemctl --user restart resource-leased     # drops all leases, see below
journalctl --user -u resource-leased -f      # acquire/release/reclaim log
loginctl enable-linger "$USER"               # keep running while logged out
```

## Limitations

- **Leases are held in memory.** A daemon restart forgets them while their
  owners keep working. Check `rlease status` first. `install` will not restart
  a daemon that has active leases.
- Not a security boundary: status and busy replies include tokens.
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
