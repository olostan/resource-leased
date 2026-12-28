# Integration snippets

Exit codes: `0` success, `75` busy or timed out, `1` error.

## Bash

```bash
#!/usr/bin/env bash
set -euo pipefail

token=$(rlease acquire gpu0 --ttl 30m --wait 10m --owner train)
trap 'rlease release gpu0 --token "$token"' EXIT
CUDA_VISIBLE_DEVICES=0 ./train.sh
```

The default owner pid is the script itself, so even `kill -9` frees the GPU.

## Fish

```fish
function with-gpu0 --description 'run a command while holding gpu0'
    set -l token (rlease acquire gpu0 --pid $fish_pid --ttl 30m --wait 10m --owner fish)
    or return $status
    env CUDA_VISIBLE_DEVICES=0 $argv
    set -l code $status
    rlease release gpu0 --token $token >/dev/null
    return $code
end
```

In an interactive shell the lease is bound to the shell, so if the function is
interrupted before releasing, run `rlease release gpu0 --pid $fish_pid`.

## Python

Use the [`rlease` package](../clients/python/README.md).

## Go

Use the [`rlease` package](../rlease/rlease.go):
`go get github.com/olostan/resource-leased/rlease`.

## Other languages

Send `POST /v1/acquire` with `"hold_connection": true`, keep the connection
open while you work, and close it to release. See [API.md](API.md).
