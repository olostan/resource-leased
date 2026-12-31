# Configuration

One YAML (or JSON) file describes the daemon and its resources. With no file,
the built-in defaults apply: two resources, `gpu0` and `gpu1`. The annotated
default is [configs/config.example.yaml](../configs/config.example.yaml).

`rlease config` shows the settings in effect and checks the file without a
daemon. `rlease reload` applies changes, keeping leases and the queue. A file
with an error changes nothing. Unknown keys are errors.

## Where the file is

| | For yourself | System service |
|---|---|---|
| Linux | `~/.config/resource-leased/config.yaml` | `/etc/resource-leased/config.yaml` |
| macOS | `~/.config/resource-leased/config.yaml` | `/Library/Application Support/resource-leased/config.yaml` |
| Windows | `%LOCALAPPDATA%\resource-leased\config.yaml` | `%ProgramData%\resource-leased\config.yaml` |

`--config FILE` or `$RLEASE_CONFIG` selects another. `XDG_CONFIG_HOME` is
honoured on Linux and macOS.

## Daemon settings

| Key | Default | Meaning | Applied by |
|---|---|---|---|
| `http` | `127.0.0.1:17420` | localhost HTTP API; `""` disables it. Only 127.0.0.1 is accepted | restart |
| `socket` | per user, see below | Unix socket path | restart |
| `socket_mode` | `"0600"` | who may connect: `"0600"` you, `"0660"` a group, `"0666"` everyone. Not used on Windows | restart |
| `socket_group` | none | group that owns the socket; the daemon's account must be a member. Not used on Windows | restart |
| `sweep_interval` | `2s` | how often lease owners are checked for liveness | reload |
| `default_ttl` | `30m` | advisory duration when a caller gives none | reload |
| `unload_timeout` | `1m` | how long an `unload` command may run. The Python client stops waiting 90s after its `wait` | reload |
| `history_file` | see below | usage history (absolute path); `""` disables it | reload |
| `history_max_mb` | `10` | size at which history rotates; one old file is kept | reload |
| `log_file` | none (stderr) | log here (absolute path) | restart |

Default socket: `$XDG_RUNTIME_DIR/resource-leased.sock`, else
`/tmp/resource-leased-<uid>.sock`; on Windows
`%LOCALAPPDATA%\resource-leased\rlease.sock`. Default history:
`~/.local/state/resource-leased/history.jsonl`; on Windows next to the config.
`install --system` writes the system socket and history paths into its config.

The `daemon` command's `--socket`, `--http` and `--log-file` override the file.

## Sharing a daemon between accounts

Set by `install --system`; by hand it takes three settings:

```yaml
socket: /run/resource-leased/rlease.sock
socket_mode: "0660"
socket_group: gpu
http: ""          # any local user can reach HTTP, whatever the group
```

Everyone who may connect is trusted equally: they see each other's lease tokens,
can release each other's leases, can reload the config, and can trigger the
`unload` commands, which run as the daemon's account.

## Resources

```yaml
resources:
  gpu0:                          # the name used to lease it
    description: "RTX 4090"      # shown in status
    aliases: [big, "4090"]       # other accepted names
    env:                         # hints returned to the lease holder
      CUDA_VISIBLE_DEVICES: "0"
  llm:
    endpoint: "http://127.0.0.1:8080"   # lets tools match a server to a resource
    labels: {kind: llm}
    requires: [gpu0]             # leased together, all or nothing
    shared_by: use               # holders with the same --use run side by side
    unload: ["/usr/bin/python3", "-I", "/path/to/llama-unload.py", "http://127.0.0.1:8080"]
```

A resource is anything you want programs to take turns on; it need not be a GPU.
`requires` may list only plain resources. `env` is only a hint: check GPU
numbering with `nvidia-smi -L`, and set `CUDA_DEVICE_ORDER=PCI_BUS_ID` to make
CUDA use the same order. `endpoint` must not contain credentials.

`unload` is a command and its arguments, run without a shell before a required
resource goes to someone who is not leasing the composite. It gets the daemon's
environment plus `RLEASE_RESOURCE` and `RLEASE_COMPOSITE`. If it fails, nothing
is leased.

Removing a resource, or changing its `requires`, is refused while it is held or
waited for.

## Client settings

| Setting | Meaning |
|---|---|
| `$RLEASE_SOCKET` or `--socket` | the daemon's socket |
| `$RLEASE_URL` | use the HTTP API, for example `http://127.0.0.1:17420` |

With neither, a client uses your own daemon if one is there, else the system
one. A client refuses a socket owned by another user in a directory anyone can
write to, such as `/tmp`.

The CLI also reads your config file for a non-default `socket`.
