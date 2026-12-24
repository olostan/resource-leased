# HTTP API

The same JSON API is served on:

- the Unix socket `$XDG_RUNTIME_DIR/resource-leased.sock` (fallback
  `/tmp/resource-leased-$UID.sock`), mode 0600;
- `http://127.0.0.1:17420` (`http:` in the config). Any local user can reach
  it; set `http: ""` to disable. Requests with an `Origin` header or a
  non-local `Host` get 403, so web pages cannot drive it.

```sh
S=$XDG_RUNTIME_DIR/resource-leased.sock
```

Durations are Go durations: `90s`, `30m`, `2h`, `1h30m` (no `d`).

## GET /v1/status

```sh
curl -s --unix-socket $S http://localhost/v1/status
```

```json
{"resources":[{"name":"gpu0","description":"RTX 3080 Ti","aliases":["3080ti"],
 "env":{"CUDA_VISIBLE_DEVICES":"0"},"busy":true,"waiters":0,
 "lease":{"lease_id":"9f2c4a1b7e0d3c55","resource":"gpu0","owner":"train",
  "pid":4242,"bound":"pid","started_at":"2026-01-01T12:00:00Z",
  "expires_at":"2026-01-01T12:30:00Z","remaining_seconds":1790}}]}
```

`remaining_seconds` is negative when overdue; the lease is still held.

`leases` lists every lease using that hardware, so a lease on `llm` also appears
under `gpu0`; `lease` is the one expected to last longest. Each lease names the
`resource` it was taken on and its `use`. `requires` and `shared` describe the
configuration.

## POST /v1/acquire

| Field | Meaning |
|---|---|
| `resource` | name or alias (required) |
| `use` | what it is for, e.g. a model name: up to 128 of `A-Za-z0-9._:/+-`. Equal values share a `shared_by: use` resource |
| `pid` | owner process; required unless `hold_connection` |
| `ttl` | advisory ETA, counted from the grant; default `default_ttl` |
| `wait` | queue (FIFO) for up to this long; default no wait |
| `owner` | label shown to others |
| `hold_connection` | tie the lease to this request's connection |

```sh
curl -s --unix-socket $S http://localhost/v1/acquire \
  -d "{\"resource\":\"gpu0\",\"pid\":$$,\"ttl\":\"30m\",\"wait\":\"5m\",\"owner\":\"me\"}"
```

`200`: `{"acquired":true,"lease":{...},"env":{...}}`
`409`: `{"error":"busy","message":"...","lease":{...},"holders":2,"waiters":1}`,
where `lease` is the blocking lease expected to last longest (it may be on
another resource that shares hardware), `holders` counts the blocking leases
and `waiters` the queued requests for the same hardware.
`502`: `{"error":"unload_failed"}`: an `unload` command failed; nothing is held.

Closing the connection while waiting withdraws the request.

### Stream-bound leases

With `"hold_connection": true` the response is `application/x-ndjson`: the
acquire reply is the first line, and the lease lasts while the connection stays
open. If the lease ends some other way (release call, or a supplied `pid`
exits), a second line `{"released":true}` is sent and the stream ends.

```sh
curl -sN --unix-socket $S http://localhost/v1/acquire \
  -d '{"resource":"gpu0","hold_connection":true,"owner":"curl"}'   # Ctrl-C releases
```

## POST /v1/release

`{"resource", "token"}` or `{"resource", "pid"}`. A token, if given, wins.

```sh
curl -s --unix-socket $S http://localhost/v1/release -d "{\"resource\":\"gpu0\",\"pid\":$$}"
```

Always `200` for a known resource: `{"released":true}`, or `{"released":false}`
if the caller holds nothing there. Release on the resource you acquired (`llm`,
not `gpu0`). By `pid`, all of that process's leases on it are released; renew
by `pid` likewise renews all of them.

## POST /v1/renew

`{"resource", "ttl", "token"|"pid"}` sets `expires_at = now + ttl`. `200` with
`lease`, or `409 {"error":"not_holder"}`.

```sh
curl -s --unix-socket $S http://localhost/v1/renew -d "{\"resource\":\"gpu0\",\"pid\":$$,\"ttl\":\"20m\"}"
```

## GET /v1/events

Server-sent events: `acquire`, `renew`, `release`, `reclaim`. Each `data:` is
`{"type","time","lease"}`. A subscriber that falls behind loses events; use
status for the truth.

```sh
curl -sN --unix-socket $S http://localhost/v1/events
```

## Errors

| HTTP | `error` |
|---|---|
| 400 | `invalid` (bad JSON or duration, missing or dead pid) |
| 403 | `forbidden` (TCP listener only) |
| 404 | `unknown_resource` |
| 405 | `invalid` |
| 409 | `busy`, `not_holder` |
| 502 | `unload_failed` |
| 503 | `shutting_down` |
