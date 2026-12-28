# Using shared GPUs and other local resources

Before using a GPU or a shared model endpoint, lease it with `rlease`
(`rlease --help` explains everything needed). See what
exists with `rlease status --json`.

## Preferred: one command, one process

```sh
bash -c '
  token=$(rlease acquire gpu0 --pid $$ --ttl 20m --wait 8m --owner "agent:myproject") || exit $?
  trap "rlease release gpu0 --token $token" EXIT
  CUDA_VISIBLE_DEVICES=0 python train.py
'
```

## Priority

Add `--priority low` for background work (summaries, indexing, batch runs) and
`--priority high` only when a person is waiting for the answer.

## Using the local model server

`rlease status --json` shows each resource's `endpoint`; lease the one matching
the server you call. If it is `llm`, lease it with the model name around your calls:

```bash
token=$(rlease acquire llm --pid $$ --use qwen4 --ttl 5m --wait 8m --owner "agent:myproject")
```

Others using the same model share it. Release on `llm` when done. Keep the token
and the calls in one shell command (see rule 1).

## Rules

1. **The lease dies with its owner process.** If your tool runs each command in
   a fresh shell, a lease taken in one call is reclaimed within seconds. Either
   do everything in one command (above), or pass `--pid` of a process that lives
   as long as the work, such as the job you started:
   `python serve.py & rlease acquire gpu0 --pid $! || kill $!`
   (acquire before the job touches the GPU if it may be busy).
2. Exit code `75` means busy. Do not use the resource. The message says who has
   it and when they expect to finish. Wait with `--wait`, do other work, or tell
   the user. Keep `--wait` below your tool's command timeout.
   Waiting queues you in turn, but only while the command runs. For a long queue,
   run `acquire --wait 1h` as a background command.
3. Release as soon as the GPU work is done, then re-acquire later if needed.
4. `--ttl` is an estimate for others. Running long? `rlease renew gpu0 --ttl 15m --token "$token"`.
5. Never release a lease you did not acquire, even though status shows its
   token. Never restart the daemon to clear a lock.

`--json` output: `{"acquired":true,"lease":{"lease_id","resource","owner","pid",
"bound","started_at","expires_at","remaining_seconds"},"env":{}}`, or on failure
`{"error":"busy","message","lease":{holder},"waiters":N}`.
Negative `remaining_seconds` means overdue. Full API: [docs/API.md](docs/API.md).
