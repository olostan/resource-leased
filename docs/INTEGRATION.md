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

## Python (stdlib, stream-bound)

The lease lasts exactly as long as the connection: no pid, no cleanup to forget.

```python
import contextlib, http.client, json, os, socket

SOCKET = os.environ.get("RLEASE_SOCKET") or (
    os.path.join(os.environ["XDG_RUNTIME_DIR"], "resource-leased.sock")
    if os.environ.get("XDG_RUNTIME_DIR")
    else f"/tmp/resource-leased-{os.getuid()}.sock")


class Busy(Exception):
    pass


class _UnixConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.connect(SOCKET)


@contextlib.contextmanager
def lease(resource, ttl="30m", wait="0s", owner="python", use=""):
    conn = _UnixConnection("localhost")
    try:
        conn.request("POST", "/v1/acquire", json.dumps({
            "resource": resource, "ttl": ttl, "wait": wait,
            "owner": owner, "use": use, "hold_connection": True}))
        resp = conn.getresponse()
        reply = json.loads(resp.readline())
        if resp.status == 409:
            raise Busy(reply["message"])
        if resp.status != 200:
            raise RuntimeError(reply.get("message"))
        yield reply
    finally:
        conn.close()
```

```python
with lease("gpu0", ttl="20m", wait="10m") as got:
    os.environ.update(got.get("env", {}))  # before importing torch
    ...
```

Using a model server shared with other tools:

```python
with lease("llm", use="qwen4", ttl="5m", wait="10m"):
    ...  # call http://127.0.0.1:8080 with "model": "qwen4"
```

A daemon restart ends the stream without telling your code until it reads.

## Go (stream-bound)

```go
// Lease holds resource until the returned function is called or the process exits.
func Lease(ctx context.Context, resource, wait string) (release func() error, err error) {
	sock := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "resource-leased.sock")
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	body, err := json.Marshal(map[string]any{"resource": resource, "wait": wait, "hold_connection": true})
	if err != nil {
		return nil, err
	}
	// ctx covers the whole lease: cancelling it releases.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/acquire", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("acquire %s: %s: %s", resource, resp.Status, msg)
	}
	return resp.Body.Close, nil
}
```
