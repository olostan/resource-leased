# Installing resource-leased

The daemon runs on Linux, macOS and Windows. Install it **for yourself** (the
usual choice) or **for the whole machine**, when several accounts share the
hardware.

| | For yourself | For the whole machine |
|---|---|---|
| Linux | systemd user service | systemd system service |
| macOS | launchd agent | launchd daemon |
| Windows | starts at logon | Windows service |
| Who may use it | you | a group, or every local user (Windows: every local user) |
| Needs root/Administrator | no | yes |

`resource-leased install` does all of it. Running it again upgrades: your config
is kept, and a daemon holding leases is not restarted.

- [Get the program](#get-the-program)
- [Linux](#linux)
- [macOS](#macos)
- [Windows](#windows)
- [Other service managers and containers](#other-service-managers-and-containers)
- [Check it works](#check-it-works)

## Get the program

**Download** the archive for your system from the
[releases page](https://github.com/olostan/resource-leased/releases) (binaries
are attached from the first release after v0.1.0) and unpack it. Verify it
against `SHA256SUMS`.

**Or build it** with Go 1.22 or later:

```sh
git clone https://github.com/olostan/resource-leased && cd resource-leased
go build -o bin/resource-leased ./cmd/resource-leased    # Windows: -o bin/resource-leased.exe
```

The commands below run the program from where you built or unpacked it; adjust
`bin/resource-leased` to match.

## Linux

### For yourself

Needs a systemd user session.

```sh
bin/resource-leased install
rlease status
```

| What | Where |
|---|---|
| program | `~/.local/bin/resource-leased`, with the link `rlease` |
| config | `~/.config/resource-leased/config.yaml` |
| service | `~/.config/systemd/user/resource-leased.service` |
| socket | `$XDG_RUNTIME_DIR/resource-leased.sock` |
| history | `~/.local/state/resource-leased/history.jsonl` |

Make sure `~/.local/bin` is on your `PATH`. To keep the daemon running while you
are logged out: `loginctl enable-linger "$USER"`.

```sh
systemctl --user status resource-leased
systemctl --user restart resource-leased     # forgets all leases
journalctl --user -u resource-leased -f      # acquire/release/reclaim log
bin/resource-leased uninstall                # keeps the config
```

### For the whole machine

Create a group for the people and services that share the hardware, then
install:

```sh
sudo groupadd gpu
sudo usermod -aG gpu alice        # each user; they must log in again
sudo bin/resource-leased install --system --group gpu
```

| What | Where |
|---|---|
| program | `/usr/local/bin/resource-leased`, with the link `rlease` |
| config | `/etc/resource-leased/config.yaml` |
| service | `/etc/systemd/system/resource-leased.service` |
| socket | `/run/resource-leased/rlease.sock` (mode 0660, group `gpu`) |
| history | `/var/lib/resource-leased/history.jsonl` |

```sh
sudo systemctl status resource-leased
sudo systemctl reload resource-leased     # or, as a member of the group: rlease reload
journalctl -u resource-leased -f
sudo bin/resource-leased uninstall --system
```

The service runs as an unprivileged account that systemd creates on the fly
(`DynamicUser=yes`), which also means a sandbox: unload commands cannot write to
the system or to home directories, and get a private `/tmp`. To run as an
account you manage instead, add `--user NAME`.

`--all-users` instead of `--group` lets every local user in.

## macOS

### For yourself

```sh
bin/resource-leased install
rlease status
```

| What | Where |
|---|---|
| program | `~/.local/bin/resource-leased`, with the link `rlease` |
| config | `~/.config/resource-leased/config.yaml` |
| service | `~/Library/LaunchAgents/io.github.olostan.resource-leased.plist` |
| socket | `/tmp/resource-leased-<uid>.sock` |
| log | `~/Library/Logs/resource-leased.log` |

Add `~/.local/bin` to your `PATH` if it is not there. The agent runs while you
are logged in.

```sh
launchctl print gui/$(id -u)/io.github.olostan.resource-leased
launchctl kickstart -k gui/$(id -u)/io.github.olostan.resource-leased   # restart, forgets leases
bin/resource-leased uninstall
```

A downloaded binary may be quarantined by Gatekeeper. Releases are not signed or
notarized; after verifying the checksum, remove the flag with
`xattr -d com.apple.quarantine resource-leased`.

### For the whole machine

```sh
sudo dseditgroup -o create gpu
sudo dseditgroup -o edit -a alice -t user gpu      # each user; log in again
sudo bin/resource-leased install --system --group gpu
```

| What | Where |
|---|---|
| program | `/usr/local/bin/resource-leased`, with the link `rlease` |
| config | `/Library/Application Support/resource-leased/config.yaml` |
| service | `/Library/LaunchDaemons/io.github.olostan.resource-leased.plist` |
| socket | `/Library/Application Support/resource-leased/run/rlease.sock` |
| history and log | `/Library/Application Support/resource-leased/state/` |

The daemon runs as `nobody` (or `--user NAME`) with the group you gave. Other
programs running as `nobody` can therefore use it too and write its history;
name a dedicated account with `--user` if that matters.
`--all-users` lets every local user in.

```sh
sudo launchctl print system/io.github.olostan.resource-leased
sudo bin/resource-leased uninstall --system
```

## Windows

Windows 10 version 1803 or later (for Unix sockets). Commands are PowerShell.

### For yourself

```powershell
.\bin\resource-leased.exe install
```

| What | Where |
|---|---|
| program | `%LOCALAPPDATA%\Programs\resource-leased\` (`resource-leased.exe`, `rlease.exe`) |
| config, log, socket, history | `%LOCALAPPDATA%\resource-leased\` |
| start at logon | registry value `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\resource-leased` |

The installer prints the folder to add to your `PATH`. The daemon runs in the
background from logon to logoff. Nothing restarts it if it stops; run
`install` again to start it.

```powershell
.\bin\resource-leased.exe uninstall
```

### For the whole machine

In an elevated (Administrator) PowerShell:

```powershell
.\bin\resource-leased.exe install --system
```

| What | Where |
|---|---|
| program | `%ProgramFiles%\resource-leased\` |
| config, log | `%ProgramData%\resource-leased\` (only Administrators may change them) |
| socket, history | `%ProgramData%\resource-leased\run\`, `...\state\` |
| service | `resource-leased`, running as LocalSystem, restarted on failure |

Every local user may use it; there is no group setting on Windows. Because it
runs as LocalSystem, so do its `unload` commands: point them only at programs
and scripts that ordinary users cannot modify.

```powershell
Get-Service resource-leased
Restart-Service resource-leased          # forgets all leases
.\bin\resource-leased.exe uninstall --system
```

### Notes for Windows

- A lease taken by `rlease acquire` belongs to the process that ran it, such as
  your PowerShell window. In `cmd.exe` `for /f` loops and Git Bash, the direct
  parent may be a short-lived process: pass `--pid` explicitly. In Git Bash, the
  Windows PID of the shell is `$(cat /proc/$$/winpid)`.
- The Python client uses HTTP on Windows, so keep `http` enabled for it.
- In a config, write paths with forward slashes or in single quotes:
  `'C:\tools\unload.cmd'`.

## Other service managers and containers

`resource-leased daemon` is an ordinary foreground program. Give it a config and
run it under anything:

```sh
resource-leased daemon --config /etc/resource-leased/config.yaml
```

It stops cleanly on SIGTERM and reloads its config on SIGHUP (not on Windows;
use `rlease reload`). `--detach` leaves it running in the background instead,
for systems without a service manager.

Processes are watched by PID, so the daemon must see the same PIDs as its
clients. A client in a container, or on the far side of another PID namespace,
should use a stream-bound lease (`hold_connection`, as the Python and Go clients
do).

FreeBSD and other systems are not supported.

## Check it works

```sh
rlease config       # which config and socket are in effect
rlease version      # client and daemon versions
rlease resources    # what can be leased
```

Then edit the config to describe your hardware and run `rlease reload`. See
[CONFIGURATION.md](CONFIGURATION.md).
