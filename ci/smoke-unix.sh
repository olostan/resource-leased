#!/usr/bin/env bash
# Copyright 2026 Valentyn Shybanov
# SPDX-License-Identifier: Apache-2.0
#
# Installs the daemon for real, as a user service and then system-wide, and uses
# it. It changes the machine: run it only on a disposable CI runner.
set -euxo pipefail
[ "${GITHUB_ACTIONS:-}" = true ] || { echo "CI only" >&2; exit 1; }

os=$(uname)
if [ "$os" = Linux ]; then
  sudo loginctl enable-linger "$USER"
  export XDG_RUNTIME_DIR=/run/user/$(id -u)
  for _ in $(seq 50); do [ -S "$XDG_RUNTIME_DIR/bus" ] && break; sleep 0.2; done
fi

wait_for() { # command...
  for _ in $(seq 50); do "$@" >/dev/null 2>&1 && return; sleep 0.2; done
  "$@"
}

# A lease taken in $(...) belongs to this script, not the short-lived subshell.
check_lease() { # rlease
  local rlease=$1 token
  token=$("$rlease" acquire gpu0 2>/dev/null)
  "$rlease" status --json | grep -q "\"pid\":$$[,}]"
  "$rlease" release gpu0 --token "$token"
}

bin/resource-leased install
user=$HOME/.local/bin/rlease
wait_for "$user" version
"$user" resources
check_lease "$user"
"$user" reload
bin/resource-leased uninstall

# System-wide, for the members of a group. It has its own config under /etc or
# /Library, so the user's config does not get in the way.
if [ "$os" = Linux ]; then
  sudo groupadd rlgpu
  sudo usermod -aG rlgpu "$USER"
else
  sudo dseditgroup -o create rlgpu
  sudo dseditgroup -o edit -a "$USER" -t user rlgpu
fi
sudo bin/resource-leased install --system --group rlgpu
system=/usr/local/bin/rlease
# A new sudo session picks up the group membership.
member() { sudo -u "$USER" env -u XDG_RUNTIME_DIR "$@"; }
wait_for member "$system" version || { sudo journalctl -u resource-leased || true; exit 1; }
member "$system" resources
member bash -c "$(declare -f check_lease); check_lease $system"
# "daemon" is an account outside the group. ("nobody" runs the daemon on macOS.)
# HOME=/ keeps it from looking for a config in a directory it cannot read.
if [ "$os" = Linux ]; then sock=/run/resource-leased/rlease.sock
else sock="/Library/Application Support/resource-leased/run/rlease.sock"; fi
ls -l "$sock"
if out=$(sudo -u daemon env -u XDG_RUNTIME_DIR -u XDG_CONFIG_HOME HOME=/ "$system" resources 2>&1); then
  echo "a non-member reached the daemon" >&2
  exit 1
fi
# It must be the socket that refuses, not some earlier failure.
grep 'rlease.sock: connect: permission denied' <<<"$out" || { echo "$out" >&2; exit 1; }
sudo bin/resource-leased uninstall --system
