// Copyright 2026 Valentyn Shybanov
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

package main

// The help text is written for readers who have seen no other documentation,
// AI agents in particular. TestHelpCoversEverything keeps it complete.

const usage = `rlease: take turns on shared GPUs and model servers. Lease before you use one.

HOW TO USE IT
1. See what exists:   rlease resources
   (names and endpoints; "rlease status" shows who holds what, and for how long)
2. Lease, work and release in ONE shell command:

     t=$(rlease acquire llm --use qwen4 --pid $$ --ttl 5m --wait 8m \
           --owner agent:myproject) || exit $?
     trap 'rlease release llm --token "$t"' EXIT
     ...call the model...

WHICH RESOURCE?
  Calling a model server: the resource whose "endpoint" matches the server,
  with --use MODEL. Users of the same model then share it.
  Running your own GPU job: a GPU resource such as gpu0. This may unload the
  models a server has loaded.

RULES
  Exit 75 means busy: do NOT use the resource. Wait with --wait, do other
  work, or tell the user.
  The lease ends when the --pid process exits. Do not acquire in one tool
  call and do the work in another.
  Background work: --priority low. Keep --wait below your command timeout.
  Release only leases you acquired, even though status shows other tokens.

COMMANDS                 (rlease <command> --help for flags and examples)
  acquire <resource>     take a lease, optionally waiting in the queue
  release <resource>     give it back
  renew <resource>       say you need longer
  resources              what can be leased
  status                 holders and the queue
  events                 follow queue and lease events
  stats                  past usage
  reload                 apply config changes, keeping leases
  version                client and daemon versions
  daemon                 run the server in the foreground
  install                install the binary, config and systemd --user service
  uninstall              remove them (keeps the config)

Exit codes: 0 success, 75 busy or wait timed out, 1 error.
Durations look like 90s, 5m or 1h30m. Every command accepts --config FILE and
--socket PATH (or $RLEASE_CONFIG, $RLEASE_SOCKET).
`

var commandHelp = map[string]string{
	"acquire": `usage: rlease acquire <resource> [flags]

Take a lease. Prints the lease token on stdout and nothing else, so it can be
captured with $(...). The resource is a name or alias from "rlease status".

  --use WHAT      what it is for, such as a model name. On a shared resource,
                  leases with the same value run at once. Without it the lease
                  is exclusive.
  --ttl DURATION  how long you expect to need it (default 30m). Only an
                  estimate shown to others; the lease does not expire.
  --wait DURATION queue for up to this long if busy (default: fail at once).
                  Your queue position is reported on stderr.
  --priority P    low, normal (default) or high: order in the queue. Never
                  interrupts the holder.
  --owner NAME    label others see; use a stable one such as agent:myproject
  --pid N         process that owns the lease (default: your shell or script).
                  The lease ends when it exits.
  --json          print the full reply as JSON, also when busy

Exit 0: you hold it. Exit 75: busy, do not use it. Exit 1: error.

Example:
  t=$(rlease acquire gpu0 --pid $$ --ttl 20m --wait 8m --owner agent:train) || exit $?
`,
	"release": `usage: rlease release <resource> [flags]

Give a lease back. Use the resource you acquired (a lease on llm is released
on llm, not on gpu0). Releasing something you do not hold does nothing.

  --token ID      the token printed by acquire (preferred)
  --pid N         release this process's leases instead
                  (default: your shell or script)
  --json          print the reply as JSON

Example:
  rlease release gpu0 --token "$t"
`,
	"renew": `usage: rlease renew <resource> [flags]

Update the estimate others see to "this long from now".

  --ttl DURATION  how much longer you expect to need it (default 30m)
  --token ID      the token printed by acquire (preferred)
  --pid N         renew this process's leases instead
                  (default: your shell or script)
  --json          print the reply as JSON

Example:
  rlease renew gpu0 --ttl 15m --token "$t"
`,
	"resources": `usage: rlease resources [--json]

List what can be leased. Use a NAME or alias with acquire.

  ENDPOINT  the service behind the resource, if any: lease the resource that
            matches the server you are about to call
  USES      "exclusive": one holder. "shared": leases with the same --use run at
            once. "gpu0+gpu1": takes those resources too

  --json    resources[] with name, aliases, description, endpoint, labels, env,
            requires and shared
`,
	"status": `usage: rlease status [--json]

Show every resource, who holds it, when they expect to finish, and the queue.

  --json          machine-readable: resources[] with name, aliases,
                  description, endpoint, labels, env, requires, shared, busy,
                  lease, leases and waiters; queue[]; daemon version
`,
	"events": `usage: rlease events

Print queue and lease events as JSON lines until interrupted. Types: queued,
acquire, renew, release, reclaim, rejected, abandoned, unload_failed.
`,
	"stats": `usage: rlease stats [--since 24h] [--json]

Usage per resource, use and owner. Kept on this machine only.

  --since DURATION  how far back (default 24h; a week is 168h)
  --json            machine-readable
`,
	"reload": `usage: rlease reload

Make the daemon re-read its config file. Leases and the queue are kept. A bad
file, or removing a resource that is in use, changes nothing.
`,
	"version": `usage: rlease version

Show the client's and the running daemon's versions.
`,
	"daemon": `usage: resource-leased daemon [--config FILE] [--socket PATH]

Run the server in the foreground. Normally systemd does this.
`,
	"install": `usage: resource-leased install [--config FILE]

Install the binary, a default config and a systemd --user service. Safe to
repeat to upgrade; it does not restart a daemon that holds leases.
`,
	"uninstall": `usage: resource-leased uninstall

Remove the service and binary. The config is kept.
`,
}
